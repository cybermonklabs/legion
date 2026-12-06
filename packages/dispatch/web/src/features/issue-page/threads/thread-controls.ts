import { dsGhostControl, dsGhostControlStart } from "../../../components/design-controls";

/**
 * The height of Threads' own controls: 36 px below 768 px or with a coarse pointer, and 28 px
 * otherwise (dispatch://INFRA-6935/comment/bb282216-45bb-4c58-b1d8-686f5b5452a6; content U8,
 * PH-7). The design language's ghost control is 28 px, and 36 px below 768 px by the window's
 * width (`max-md:h-9`); a coarse pointer takes 36 px at every width, so a finger at 1024 px gets
 * the touch size as a phone does. No fine-pointer class sets 28 px: Tailwind writes its pointer
 * variants after its width variants, so one would win over `max-md:h-9` and draw a phone with a
 * mouse at 28 px. The shared bar keeps its own rule (`styles.css`'s `bar-control`). The 44 px
 * press square stays the `ds-control`'s own (`styles.css`).
 */
export const POINTER_HEIGHT = "pointer-coarse:h-9";

/** The line of a run that holds such a control, one control tall by the same rule. */
export const POINTER_LINE = "pointer-coarse:leading-9";

/** The square of a control drawn as its mark alone on a phone, as wide as it is tall there: 36 px
 *  below 768 px whatever the pointer. */
export const POINTER_SQUARE = "max-md:w-9";

/** A quiet control of Threads: the design language's ghost control at Threads' height. */
export const THREADS_CONTROL = `${dsGhostControl} ${POINTER_HEIGHT}`;

/** The same control where it starts its line (`dsGhostControlStart`). */
export const THREADS_CONTROL_START = `${dsGhostControlStart} ${POINTER_HEIGHT}`;
