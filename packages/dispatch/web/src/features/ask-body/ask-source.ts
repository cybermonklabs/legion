/**
 * How an open ask's person was reached (dispatch://INFRA-7682/spec#b-ask-source): the step of
 * `coalesce(a.asked_of, i.assignee, p.default_assignee)` that gave `waiting_on_person`, which the
 * server names beside it (`waiting_on_source`), read with who handed the ask on (`asked_of_by`),
 * which every ask shape carries. The card (`AskHandOn`) and the Inbox row (`AskShortRow`) both
 * draw the words `askSourceLine` gives.
 *
 * This file, as every file under `features/ask-body/`, imports no file under
 * `features/issue-page/` (R22).
 */
import type { Ask } from "../../api/types";
import { ASK_HAND_ON_WORDS } from "./ask-body-words";

/**
 * The cases, from the step and who handed the ask on:
 *
 * - `named`: the ask's own `asked_of` gave the person, and nobody handed it on, so the asker named
 *   them (a producer outside this tree; no path of this one names a person on a new ask).
 * - `handed_on`: the ask's own `asked_of`, which a person handed it on to.
 * - `handed_back`: the issue's assignee, after a person handed the ask back to them, which
 *   empties `asked_of` and keeps who did it.
 * - `assignee`: the issue's assignee, whom nobody handed the ask to.
 * - `default_assignee`: the project's default assignee, a hand-back's included: one whose issue
 *   has lost its assignee since.
 * - `none`: no step gave a person.
 * - `unknown`: the server named no step, as a Dispatch older than the field answers, or one this
 *   build does not know.
 */
export type AskSourceCase =
  | "named"
  | "handed_on"
  | "handed_back"
  | "assignee"
  | "default_assignee"
  | "none"
  | "unknown";

/** The fields the case is read from. */
type SourceFields = Pick<Ask, "asked_of_at" | "asked_of_by" | "waiting_on_source">;

/** Which case `ask` is (`AskSourceCase`). */
export function askSource(ask: SourceFields): AskSourceCase {
  const handed = (ask.asked_of_by ?? "") !== "";
  switch (ask.waiting_on_source) {
    case "asked_of":
      return handed ? "handed_on" : "named";
    case "assignee":
      return handed ? "handed_back" : "assignee";
    case "default_assignee":
      return "default_assignee";
    case "none":
      return "none";
    default:
      return "unknown";
  }
}

/** The line after the badge that says how the person was reached: its words, then, where the
 *  line names who handed the ask on or back, that person's login and when they did it. */
export interface AskSourceLine {
  /** When the ask was handed on or back, where the line names who did it and the ask says when. */
  readonly at: string | null;
  /** Who handed the ask on or back, where the line names them. */
  readonly by: string | null;
  readonly words: string;
}

/**
 * The line `ask` draws after the badge, or null where the badge says it all: an ask no step gave
 * a person, whose badge says it is asked of nobody. Where the server named no step the line is
 * today's, lower-case, which names who handed the ask on only where the ask says when, and
 * otherwise draws nothing.
 */
export function askSourceLine(ask: SourceFields): AskSourceLine | null {
  const by = ask.asked_of_by ?? "";
  const at = ask.asked_of_at ?? null;
  const words = ASK_HAND_ON_WORDS.source;
  switch (askSource(ask)) {
    case "named":
      return { at: null, by: null, words: words.named };
    case "handed_on":
      return { at, by, words: words.handed_on_by };
    case "handed_back":
      return { at, by, words: words.handed_back_by };
    case "assignee":
      return { at: null, by: null, words: words.assignee };
    case "default_assignee":
      return { at: null, by: null, words: words.default_assignee };
    case "none":
      return null;
    case "unknown":
      return by === "" || at === null ? null : { at, by, words: ASK_HAND_ON_WORDS.handed_on_by };
  }
}
