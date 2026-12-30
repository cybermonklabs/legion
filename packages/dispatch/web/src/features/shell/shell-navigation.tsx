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

export function ShellSearchButton({ className }: { className: string }): ReactNode {
  const search = useContext(ShellSearchContext);
  if (search === undefined) return null;
  return (
    // biome-ignore lint/plugin/native-control: Search takes the page header's own control look, as Open navigation beside it does; the design Button takes no className, so it cannot draw this control
    <button
      aria-expanded={search.open}
      aria-haspopup="dialog"
      aria-label="Search and actions"
      className={`relative touch-floor:before:absolute touch-floor:before:top-1/2 touch-floor:before:left-1/2 touch-floor:before:size-full touch-floor:before:min-h-11 touch-floor:before:min-w-11 touch-floor:before:-translate-1/2 ${className}`}
      onClick={search.onOpen}
      type="button"
    >
      <span>
        <svg
          aria-hidden="true"
          className="inline-block size-[1em] align-middle"
          viewBox="0 0 16 16"
        >
          <path
            d="M7 2.5a4.5 4.5 0 1 0 0 9 4.5 4.5 0 0 0 0-9ZM10.5 10.5l3 3"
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

export function ShellNavigationButton({ className }: { className: string }): ReactNode {
  const navigation = useContext(ShellNavigationContext);
  const hold = navigation?.hold;
  useLayoutEffect(() => hold?.(), [hold]);
  if (navigation === undefined) return null;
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
