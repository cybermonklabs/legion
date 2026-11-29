import { createContext, type ReactNode, useContext, useLayoutEffect } from "react";

/**
 * The shell's navigation, for a page that draws the control opening it: on the issue page below
 * the phone's width, and on the Inbox page on a phone, the shell draws no bar of its own, and the
 * page's header carries the `☰` that opens the navigation over the page (R14, the 390 px
 * picture). `undefined` wherever the shell draws that control itself, and outside the shell.
 */
export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: () => void;
  /** Tells the shell that the page draws the control, for as long as the returned release is
   *  not called: the shell draws its own bar wherever no page does, so a page that has not drawn
   *  its header yet (loading, failed, or a fallback in its place) leaves the shell's Menu. */
  readonly hold: () => () => void;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

export function useShellNavigation(): ShellNavigation | undefined {
  return useContext(ShellNavigationContext);
}

/**
 * The control that opens the shell's navigation from a page's header, where the shell provides
 * it, and nothing elsewhere: three strokes drawn as a shape, and not the text ☰, which the page's
 * typeface lacks: as text it was drawn in a face of the reader's own machine, at that face's
 * width. The shape hides itself from assistive technology and holds no words; its span keeps the
 * control's line, and the shape is one `em` of the control's own type. While it is drawn the
 * shell draws no bar of its own (`hold`).
 */
export function ShellNavigationButton({ className }: { className: string }): ReactNode {
  const navigation = useShellNavigation();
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
