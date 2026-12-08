import type { ReactNode } from "react";

import type { AskOptionWithTrees } from "../../api/types";
import { usePageWords } from "../../components/tooltips";
import {
  pageMarkBg,
  pageRowHoverBg,
  pageStateText,
  selectedCardBg,
  successText,
  surfaceMutedHoverBg,
  textOptionDescription,
  textPrimaryOnSurface,
} from "../../theme/classes";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import type { TextSource } from "../refs/text-references";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

/** The shape of an option's row the reader may choose, whichever palette draws it: no box and
 *  no side padding, so its 16 px mark starts on the card's content edge and its words on the
 *  28 px indent, where the kind's word, the asker's name and a recorded option's words stand
 *  too (`RECORD_SHAPE`; the design's Part 5, 21.2 rules 1 and 6; the triage's item 34, which
 *  read the words 41 px in). What a row is - under the pointer, chosen - its fill says, which
 *  runs from that edge to the card's other one; a picked row is its mark and its words at full
 *  strength (22.4 fault 7, rule 8's "Use fewer borders"). */
const ROW_SHAPE = "flex min-h-11 items-start gap-3 rounded-lg py-3 text-sm leading-5";

/** The shape of a recorded option (`AskRecordRow`): no box and no fill, the ✓ alone marking
 *  what was chosen, so a settled ask reads as one body (CR-3 of
 *  dispatch://INFRA-6758/comment/9d21f1bd-ca68-4678-895d-1819530de5be; c-fixes row 22). The ✓
 *  stands in the 20 px mark column of the named indent, so a record's words start where a
 *  choosable option's do (the triage's item 34, which read them 20 px in). */
const RECORD_SHAPE = "flex min-h-7 items-start gap-2 text-sm";

/**
 * The colours of an option's row by the palette its host hands (`AskPalette`), as
 * `issue-page/DecisionActions.tsx` keeps its own: `main`'s are the classes every surface of
 * today's pages draws, and the new issue page's take the role `main`'s colour has - a row under
 * the pointer is on the mark grey (`pageRowHoverBg`), a chosen choice stands on it where `main`
 * draws its selected card, the label is the ink and the description the muted grey. A row draws
 * no rule of its own: the fill says what it is, and the mark and the words say what was chosen
 * (the design's Part 5, 22.4 fault 7 and rule 8). A recorded choice takes no fill at all: its
 * ✓ is the one mark on it, in the ink (`tick`), and in the passed green only where the choice
 * approved (`passed`): green is for done, approved and checks passed alone, and a picked
 * "Request changes" or a question's picked option drew it too (the design's Part 5, 21.2 rule
 * 7). Each pair is
 * one `theme/classes.ts` registers for the page (the ink and the muted grey on the paper and
 * on the mark grey).
 *
 * `ring` is a radio's own ring while it is not picked: the muted grey, around the ground the row
 * stands on. A picked radio is the browser's own. A radio drawn by the browser in the dark
 * scheme is a filled grey disc, which read as picked beside the picked one, where the light
 * scheme's is an empty ring.
 */
const TONES = {
  main: {
    choice: `cursor-pointer ${surfaceMutedHoverBg}`,
    chosen: `cursor-pointer ${selectedCardBg}`,
    description: textOptionDescription,
    label: textPrimaryOnSurface,
    passed: successText,
    ring: "border-ink-muted",
    tick: textPrimaryOnSurface,
  },
  page: {
    choice: `cursor-pointer ${pageRowHoverBg}`,
    chosen: `cursor-pointer ${pageMarkBg}`,
    description: pageMutedText,
    label: pageInkText,
    passed: pageStateText.passed,
    ring: "border-page-quiet",
    tick: pageInkText,
  },
} as const;

/** The label/description column is a flex item; `min-w-0` overrides its `min-width: auto` so it
 *  shrinks to the row and `MarkdownBody`'s own `break-words` folds a long word. The row's parent
 *  `<fieldset>` needs `min-w-0` too: its UA default `min-inline-size: min-content` would let the
 *  longest unbroken word widen the fieldset past a narrow card before anything here applies. The
 *  label and the description are drawn inline through the caller's renderer (R17). Both are the
 *  asker's words, so inside `NoTooltips` they carry the page's mark of a value (R21): a framed
 *  card draws its options outside the answer form, which carries that mark for the rest of the
 *  body (`AskBody`), so the column carries it itself. */
function OptionText({
  option,
  palette,
  renderText,
  source,
}: {
  option: AskOptionWithTrees;
  palette: AskPalette;
  renderText: AskTextRenderer;
  source?: TextSource;
}): ReactNode {
  const page = usePageWords();
  const tones = TONES[palette];
  return (
    <span className="min-w-0 [overflow-wrap:anywhere]" {...page?.authorText}>
      <span className={`font-medium ${tones.label}`}>
        {renderText({
          markdown: option.label,
          source,
          surface: "ask-option-text",
          tree: option.label_tree,
          variant: "inline",
        })}
      </span>
      {option.description === undefined ? null : (
        <span className={`mt-1 block text-sm ${tones.description}`}>
          {renderText({
            markdown: option.description,
            source,
            surface: "ask-option-text",
            tree: option.description_tree,
            variant: "inline",
          })}
        </span>
      )}
    </span>
  );
}

/** A choosable option: a radio or checkbox row. The `name` groups radios per ask. `hotkey` marks
 * the input `data-ask-option` so the Inbox's number keys 1–9 pick it (the real options of the
 * focused ask, not Other). */
export function AskChoiceRow({
  checked,
  className = "",
  form,
  hotkey = false,
  multiple,
  name,
  onChange,
  option,
  palette = "main",
  renderText,
  source,
}: {
  checked: boolean;
  className?: string;
  /** The id of the form this option answers, where the host draws its options outside that
   *  form's own element (the ask card's, `AskBody.tsx`), so Enter in an option still submits
   *  it. Inside the form the input finds it by itself and the host passes none. */
  form?: string;
  hotkey?: boolean;
  multiple: boolean;
  name: string;
  onChange: () => void;
  option: AskOptionWithTrees;
  /** The palette the row draws in (`TONES`): `main`'s, unless the ask body's host hands the
   *  page's. */
  palette?: AskPalette;
  renderText: AskTextRenderer;
  /** The ask whose option this is (`TextSource`), so a `#id` in its label resolves against the
   *  document that ask is scoped to; none where the option is a document block's own
   *  attribute, which no ask row stands behind. */
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  // A chosen option takes the same border and fill the recorded answer shows afterwards, so
  // choosing and having chosen read alike.
  return (
    <label className={`${ROW_SHAPE} ${checked ? tones.chosen : tones.choice} ${className}`}>
      {/* The design language's 16 px mark, 2 px down so it stands beside the first 20 px line
          of the option's words (the design's Part 5, 21.2 rules 2 and 3). A radio not picked is
          an empty ring of the palette's muted grey (`ring`) in both schemes; once picked it is
          the browser's own, as it always was. */}
      <input
        checked={checked}
        className={`mt-0.5 size-4 shrink-0 ${multiple ? "" : `appearance-none rounded-full border-[1.5px] ${tones.ring} checked:appearance-auto checked:border-0`}`}
        data-ask-option={hotkey ? "" : undefined}
        form={form}
        name={name}
        onChange={onChange}
        onKeyDown={(event) => {
          // Enter in an option answers. A browser's implicit submission runs from the form's
          // own listed controls, and the ask card stands its options and its submit outside
          // the form's element, each naming it (`form`), so the submit is asked for here
          // rather than left to the browser to find across that edge.
          if (event.key !== "Enter") return;
          const owner = event.currentTarget.form;
          if (owner === null) return;
          event.preventDefault();
          owner.requestSubmit();
        }}
        type={multiple ? "checkbox" : "radio"}
      />
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </label>
  );
}

/** A recorded option: its words, with the ✓ of the one that was chosen and no box or fill
 *  around either (`RECORD_SHAPE`, CR-3). */
export function AskRecordRow({
  option,
  palette = "main",
  passed = false,
  renderText,
  selected,
  source,
}: {
  option: AskOptionWithTrees;
  /** The palette the row draws in (`TONES`), as `AskChoiceRow`'s. */
  palette?: AskPalette;
  /** Whether the choice approved: its ✓ takes the passed green. Every other choice's is the
   *  ink. */
  passed?: boolean;
  renderText: AskTextRenderer;
  selected: boolean;
  /** The ask whose option this is (`TextSource`); see `AskChoiceRow`. */
  source?: TextSource;
}): ReactNode {
  const tones = TONES[palette];
  return (
    // The mark's column is the named indent's 20 px for every row, chosen or not, so each
    // option's words start at the same x as a choosable option's, the card's kind word and its
    // asker's name: the ✓ is as wide as its glyph, and the rows stair-stepped by a pixel or
    // two beside each other (step 9's review, fix 31; the triage's item 34; the design's
    // Part 5, 21.2 rules 1 and 6).
    <li className={RECORD_SHAPE} data-selected={selected}>
      {selected ? (
        <span
          aria-label={ASK_RECORD_WORDS.option_selected}
          className={`w-5 shrink-0 text-center font-semibold ${passed ? tones.passed : tones.tick}`}
          role="img"
        >
          ✓
        </span>
      ) : (
        <span aria-hidden className="w-5 shrink-0" />
      )}
      <OptionText option={option} palette={palette} renderText={renderText} source={source} />
    </li>
  );
}
