import { dsGhostControl, dsGhostControlStart } from "../../../components/design-controls";

/**
 * The height of Threads' own controls by the pointer, as the control bar beside them draws its
 * own (`styles.css`'s `bar-control` rule; content U8, PH-7): 28 px with a fine pointer and 36 px
 * with a coarse one, at every width. The design language's ghost control is 28 px, and 36 px
 * below 768 px by the window's width (`max-md:h-9`), so with a finger at 1024 px it drew 28 px
 * beside the bar's 36 px. Tailwind writes its pointer variants after its width variants, so these
 * win over `max-md:h-9` wherever the pointer is fine or coarse. The 44 px press square stays the
 * `ds-control`'s own (`styles.css`).
 */
export const POINTER_HEIGHT = "pointer-coarse:h-9 pointer-fine:h-7";

/** The line of a run that holds such a control, one control tall by the same rule. */
export const POINTER_LINE = "pointer-coarse:leading-9 pointer-fine:leading-7";

/** The square of a control drawn as its mark alone on a phone, as wide as it is tall by the same
 *  rule (`max-md:w-9` gives it 36 px by the window's width). */
export const POINTER_SQUARE = "max-md:w-9 max-md:pointer-fine:w-7";

/** A quiet control of Threads: the design language's ghost control at the pointer's height. */
export const THREADS_CONTROL = `${dsGhostControl} ${POINTER_HEIGHT}`;

/** The same control where it starts its line (`dsGhostControlStart`). */
export const THREADS_CONTROL_START = `${dsGhostControlStart} ${POINTER_HEIGHT}`;
