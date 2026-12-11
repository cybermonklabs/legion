import { type MouseEventHandler, type ReactNode, useId } from "react";
import { Button, type ButtonVariant } from "./Button";
import { useSurface } from "./surface";

/** The `Button` variant each look draws: the sheet's own recipes (`recipes.ts`), refused or not,
 *  since `Button` paints `aria-disabled` and `disabled` alike. */
const LOOKS = {
  primary: "primary",
  secondary: "secondary",
  "secondary-compact": "secondary",
} as const satisfies Record<string, ButtonVariant>;

/**
 * A button that says why it cannot be pressed, in one of `LOOKS`, drawn by `Button`. A refusal is
 * `aria-disabled` rather than `disabled`, so the button stays in the tab order and its reason
 * reaches a keyboard and a screen reader: on `title`, and through `aria-describedby` on the line
 * that shows it (`refusalShownBy`), or, where no line on screen does, on a hidden one of the
 * button's own. A click on a refused button does nothing, a submit button's included, so the
 * refusal holds whatever the host's handler checks; a form's other ways to submit (Ctrl/Cmd+Enter)
 * remain the host's to refuse. A host that keeps its line blank until a person tries takes that
 * press as `onRefusedPress`. `busy` - a press already in flight, which its label names - holds the
 * button the same way, by `heldPress`'s rule (`held-press.ts`): `aria-disabled`, never `disabled`,
 * so the button the reader pressed keeps the focus, and a press of it does nothing, a submit
 * button's included. A busy press is no refused one: `onRefusedPress` does not hear it. `held`
 * keeps the button's own label and never lets a press reach `onPress`, but a held press of a
 * refused button is still a refused one, which `onRefusedPress` hears.
 */
export function RefusableButton({
  busy,
  children,
  className = "",
  describedBy,
  held = false,
  look = "primary",
  lookClassName,
  onMouseDown,
  onPress,
  onRefusedPress,
  refusal,
  refusalShownBy,
  type = "button",
  wordsMark,
}: {
  /** The label while a press is in flight, which holds the button: `aria-disabled`, and a press
   *  that does nothing. */
  readonly busy?: string;
  readonly children: ReactNode;
  /** Placement only: the button's look, refused or not, is this component's. */
  readonly className?: string;
  /** The id of a line on screen that bears on the press, read after the reason. */
  readonly describedBy?: string;
  /** `aria-disabled`, with the focus and the button's own label kept: a press does not reach
   *  `onPress`. A press of a button that is also refused is still a refused press, which
   *  `onRefusedPress` hears, as it does not hear a busy one. */
  readonly held?: boolean;
  readonly look?: keyof typeof LOOKS;
  /** A host-owned look, drawn over the shared variant of `look`. */
  readonly lookClassName?: string;
  /** Told of the press as it starts, before the browser moves the focus; a host that keeps the
   *  focus where it is prevents the event's default. */
  readonly onMouseDown?: MouseEventHandler<HTMLButtonElement>;
  readonly onPress?: MouseEventHandler<HTMLButtonElement>;
  /** Told of a press the refusal swallowed, for a host whose line reads nothing until then. */
  readonly onRefusedPress?: () => void;
  /** Why the button cannot be pressed, or null while it can. */
  readonly refusal: string | null;
  /** The id of the line on screen that already says `refusal`. */
  readonly refusalShownBy?: string;
  readonly type?: "button" | "submit";
  /** The mark of the words the button holds, where its host divides its own words from an
   *  author's (the ask body's `marks.pageChrome`,
   *  `packages/dispatch/web/src/features/ask-body/ask-text.tsx`). */
  readonly wordsMark?: Readonly<Record<string, string>>;
}): ReactNode {
  const surface = useSurface();
  const tooltips = surface === null;
  const ownReasonId = useId();
  const reasonId = refusal === null ? undefined : (refusalShownBy ?? ownReasonId);
  const description = [reasonId, describedBy].filter((id) => id !== undefined).join(" ");
  const hostLook = lookClassName ?? (surface === null ? "" : surface.refusableButton[look]);
  return (
    <>
      <Button
        {...wordsMark}
        aria-describedby={description === "" ? undefined : description}
        aria-disabled={refusal === null && busy === undefined && !held ? undefined : true}
        className={`${hostLook} ${className}`.trim() || undefined}
        onClick={(event) => {
          if (busy !== undefined) {
            event.preventDefault();
            return;
          }
          if (refusal !== null) {
            event.preventDefault();
            onRefusedPress?.();
            return;
          }
          if (held) {
            event.preventDefault();
            return;
          }
          onPress?.(event);
        }}
        onMouseDown={onMouseDown}
        title={tooltips ? (refusal ?? undefined) : undefined}
        type={type}
        variant={LOOKS[look]}
      >
        {busy ?? children}
      </Button>
      {refusal === null || refusalShownBy !== undefined ? null : (
        <span className="sr-only" id={ownReasonId}>
          {refusal}
        </span>
      )}
    </>
  );
}
