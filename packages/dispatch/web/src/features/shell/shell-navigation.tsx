import { IconButton } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useLayoutEffect } from "react";

export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: () => void;
  readonly hold: () => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

export function ShellNavigationButton({ className }: { className?: string }): ReactNode {
  const navigation = useContext(ShellNavigationContext);
  const hold = navigation?.hold;
  useLayoutEffect(() => hold?.(), [hold]);
  if (navigation === undefined) return null;
  if (className === undefined) {
    return (
      <IconButton
        aria-expanded={navigation.open}
        aria-haspopup="dialog"
        icon="menu"
        label="Open navigation"
        onClick={navigation.onOpen}
      />
    );
  }
  return (
    <button
      aria-expanded={navigation.open}
      aria-haspopup="dialog"
      aria-label="Open navigation"
      className={className}
      onClick={navigation.onOpen}
      type="button"
    >
      <span>
        <svg
          aria-hidden="true"
          className="inline-block size-[1em] align-middle"
          viewBox="0 0 16 16"
        >
          <path
            d="M2.5 4h11M2.5 8h11M2.5 12h11"
            fill="none"
            stroke="currentColor"
            strokeLinecap="round"
            strokeWidth="1.5"
          />
        </svg>
      </span>
    </button>
  );
}
