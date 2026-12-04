import { pillWrapShapeClassName } from "../../components/Pill";
import { badgeLow, hoverToDangerText } from "../../theme/classes";
import { secondaryButtonText } from "../../theme/shell-classes";

/** The pill a session is listed in (subscribed agents, an ask's followers). It holds a name,
 *  which can be long, so it takes the shape that wraps. */
export const sessionChipClassName = `${pillWrapShapeClassName()} gap-2 ${badgeLow.bg} ${badgeLow.text}`;

/** The chip's remove control, red on hover, and dimmed while it cannot be pressed: `disabled`, or
 *  held with `aria-disabled` (the `refused:` variant, `styles.css`). */
export const sessionRemoveButtonClassName = `font-medium ${secondaryButtonText} ${hoverToDangerText} refused:cursor-not-allowed refused:opacity-50`;
