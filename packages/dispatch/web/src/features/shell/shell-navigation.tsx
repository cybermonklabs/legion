import {
  createContext,
  type ReactNode,
  type RefCallback,
  useContext,
  useLayoutEffect,
} from "react";

/**
 * The shell's navigation, for a page that draws the control opening it: on the issue page below
 * the phone's width, and on the Inbox page on a phone, the shell draws no bar of its own, and the
 * page's header carries the `☰` that opens the navigation over the page. `undefined` wherever the
 * shell draws that control itself, and outside the shell.
 */
export interface ShellNavigation {
  readonly open: boolean;
  readonly onOpen: () => void;
  /** Tells the shell that the page draws the control, for as long as the returned release is
   *  not called. The shell reads it only on the Inbox on a phone: there it keeps its own bar,
   *  with Menu, until the Inbox has drawn its bar, so a load, a failed read or a fallback in the
   *  page's place still leaves the navigation one tap away. */
  readonly hold: () => () => void;
  /** The row or bar that holds the page's navigation control, whose bottom edge the shell
   *  measures for the widened side panel (`useShellBarBottom`). */
  readonly topBarRef?: RefCallback<HTMLElement>;
}

export const ShellNavigationContext = createContext<ShellNavigation | undefined>(undefined);

/**
 * The control that opens the shell's navigation from a page's header, where the shell provides
 * it, and nothing elsewhere. Its three strokes are a shape rather than the text ☰, which the
 * page's typeface lacks, so no typeface of the reader's machine decides its width. The shape
 * hides itself from assistive technology and holds no words; its span keeps the control's line,
 * and the shape is one `em` of the control's own type. While it is drawn it holds the shell's
 * navigation (`hold`).
 */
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
