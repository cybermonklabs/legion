import { pageStateText } from "../../../theme/classes";
import {
  CONTENTS_MARK_WORDS,
  CONTROL_LABELS,
  GLYPH_TOKENS,
  NODE_TYPE_NAMES,
  SPEC_WORDS,
  sentenceCase,
  VERIFICATION_WORDS,
} from "../page-words";
import { STATEMENT_STATES } from "../verification-filter/statement-state";
import { STATEMENT_TONES } from "../verification-filter/verification-states";
import type { ViewFilter } from "../view-row-tools";
import type { SpecMark, SpecReading } from "./spec-decided-by";

/**
 * The Spec view's states in the view row's Filter menu (design parts 5 and 5.2): the four marks a
 * statement carries - Met, Not met, Unknown and No check - each with how many of the statements
 * the view draws carry it, and what each leaves of the view. `?state=` holds the one on
 * (`view-row-tools.tsx`). Pure: the body, the Statements index and the unit rows read the same
 * rules.
 */

/** The four marks, in the order the legend and the menu draw them: a statement's three states,
 *  then No check. */
export const SPEC_STATES: readonly SpecMark[] = [...STATEMENT_STATES, "no_check"];

/** The colour each mark is drawn in, which repeats what its shape and the legend's word say
 *  (R6): a statement's state in its own colour (`STATEMENT_TONES`), and no check in the failed
 *  red. */
export const MARK_TONES: Readonly<Record<SpecMark, string>> = {
  ...STATEMENT_TONES,
  no_check: pageStateText.failed,
};

/** The shape of a mark: how a statement stands, or that no check serves it. */
export function markToken(mark: SpecMark): string {
  return mark === "no_check" ? GLYPH_TOKENS.no_check : GLYPH_TOKENS.statements[mark];
}

/** The word of a mark, in the Verification filter's own words for how a statement stands. */
export function markWord(mark: SpecMark): string {
  return mark === "no_check" ? SPEC_WORDS.no_check : VERIFICATION_WORDS.states[mark];
}

/** The mark of each statement `reading` draws, once each however many parents it is drawn
 *  under. */
export function statementMarks(reading: SpecReading): readonly SpecMark[] {
  const marks = new Map<string, SpecMark>();
  for (const group of reading.groups) {
    for (const run of group.runs) {
      for (const statement of run.statements) {
        if (!marks.has(statement.node.id)) marks.set(statement.node.id, statement.mark);
      }
    }
  }
  return [...marks.values()];
}

/** What the Spec view hands its Filter control (`ViewFilter`): "All" with every statement the
 *  view draws, then the four marks, each with its shape and how many of `marks`, the statements
 *  the view draws, carry it, out of all of them. Undefined `marks`, while the reads the marks come
 *  from are out, offers every mark with no count. */
export function specFilter(marks: readonly SpecMark[] | undefined): ViewFilter {
  return {
    all: marks?.length,
    groups: [
      {
        heading: CONTROL_LABELS.index_spec,
        states: SPEC_STATES.map((mark) => ({
          count: marks?.filter((one) => one === mark).length,
          glyph: { token: markToken(mark), tone: MARK_TONES[mark] },
          token: mark,
          word: sentenceCase(markWord(mark)),
        })),
        total: marks?.length,
        unit: { many: CONTENTS_MARK_WORDS.statements, one: NODE_TYPE_NAMES.requirement },
      },
    ],
  };
}

/** `reading` as mark `on` leaves it: each statement that carries it, in its run and under its
 *  parent, a run or a parent left with none drawn no more, and no other row, as Verification's
 *  states leave none; every row as it is under none. */
export function narrowedSpec(reading: SpecReading, on: SpecMark | undefined): SpecReading {
  if (on === undefined) return reading;
  return {
    groups: reading.groups.flatMap((group) => {
      const runs = group.runs.flatMap((run) => {
        const statements = run.statements.filter((statement) => statement.mark === on);
        return statements.length === 0 ? [] : [{ ...run, statements }];
      });
      return runs.length === 0 ? [] : [{ ...group, runs }];
    }),
    others: [],
  };
}
