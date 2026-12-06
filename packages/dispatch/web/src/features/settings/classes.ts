import { textPrimaryOnSurface } from "../../theme/classes";
import {
  inputClasses,
  primaryButtonBg,
  primaryButtonHoverBg,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";

/** The recipes every Settings section's form shares, so the sections stay in step. The table
 *  each section draws is `components/TableShell.tsx`, which owns its box, head and rows. */
/** A form field: its words over its control. `min-w-0` and the one `minmax(0,1fr)` column let
 *  the field shrink with the form's grid track, and the control with the field, so a long value
 *  - a long project name on a list's trigger - never pushes the form's last control past the
 *  viewport (Settings scrolled sideways at 1280 px on a long project name). */
export const settingsFieldLabel = `grid min-w-0 grid-cols-[minmax(0,1fr)] gap-1 text-sm font-medium ${textSecondaryOnCanvas}`;
/** A one-line field of a value: a value or a placeholder longer than the box ends in an ellipsis
 *  while the reader is not in it, rather than being cut at the box's edge with no sign. */
export const settingsMonoInput = `rounded-md px-3 py-2 font-mono text-ellipsis ${inputClasses(false)} ${textPrimaryOnSurface}`;
/** The trigger of a Settings list of the shared list's single pick, in the place of the form's
 *  `<select>`, with `settingsListText` on its text. Chromium makes a select's box its font's
 *  ascent and descent, its line gap left out, plus 1 px above and below, plus its padding, where
 *  a button takes the 20 px line the page sets. So each project row of the table stood taller
 *  than the select made it: by 2 px in DejaVu Sans, the pod's font (36 px against 34), and by
 *  1 px in WenQuanYi Zen Hei, the font the visual job's image draws (36 against 35). The text's
 *  line at the font's own edges (`text-box: trim-both text`, on a `line-height: normal` line)
 *  and 9 px above and below it give the select's box in both, measured: 34 and 35 px. */
export const settingsListTrigger = `rounded-md px-3 py-[9px] text-left leading-[normal] disabled:cursor-not-allowed disabled:opacity-50 ${inputClasses(false)} ${textPrimaryOnSurface}`;
export const settingsListText = "[text-box:trim-both_text]";
/** A Settings form's submit button. The `refused:` variant (`styles.css`) paints it the same
 *  whether it is `disabled` or held by `aria-disabled` (`held-press.ts`). */
export const settingsSubmitButton = `min-h-11 rounded-md px-4 py-2 font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-9 ${primaryButtonBg} ${primaryButtonHoverBg}`;
/** An `owner/repo` field's `pattern`: one slash between an owner and a name that hold neither a
 *  slash nor whitespace. Its slashes are escaped because browsers compile a `pattern` with the `v`
 *  flag, where an unescaped `/` inside a character class is a syntax error, and a `pattern` that
 *  does not compile checks nothing. */
export const ownerRepoPattern = "[^\\/\\s]+\\/[^\\/\\s]+";

/** What a repository box says about a value it refuses before it sends it: one that is not
 *  `owner/name` by the box's own pattern. */
export const NOT_OWNER_NAME = "Write the repository as owner/name.";

/** `pattern` as a test of a whole value, as a field's `pattern` attribute applies it: the check a
 *  repository box makes before it sends, so a typo shows at the box and not as the server's 400 a
 *  round trip later. */
export function wholeValue(pattern: string): RegExp {
  return new RegExp(`^(?:${pattern})$`);
}

/** The gap between one Settings section and the next: the spec's step between the parts of a
 *  page. The page owns the rhythm - no section sets an outer margin of its own, which is how
 *  three sections came to line up at 40px by coincidence rather than by rule. */
export const settingsSectionGap = "space-y-4";
