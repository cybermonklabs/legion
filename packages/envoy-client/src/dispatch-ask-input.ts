import { DISPATCH_ASK_QUESTION_MAX_UNITS } from "@legion/contracts";

const LIST_ITEM = /^[ \t]{0,3}(?:[-*+]|\d+[.)]|\**[A-Z][.:)]\**)[ \t]+\S/;
const OPTION_LEAD =
  /^[\s*_[(]*(?:(?:please\s+)?(?:choose|pick|select)\b[^.!?:]*|(?:(?:here are|these are)\s+)?(?:(?:the|your|two|three|\d+)\s+)?(?:options|choices|alternatives)(?:\s+(?:are|for|to)\b[^.!?:]*)?|(?:two|three|\d+)\s+ways\b[^.!?:]*):/i;
const CHOICE_QUESTION =
  /^[\s*_[(]*(?:which(?: (?:one|way|option|choice))?|which\b[^.!?:]*\b(?:should|shall|prefer|recommend)\b[^.!?:]*|what should (?:I|we) do)[?:][*_\])"'”’]*\s*$/i;
const LABEL =
  /(?:^|\s|;)\(([A-Z])\)\s+(?=\S)|(?:^|\s|;)\**[Oo]ption\s+([A-Z]|\d+)[.:)\s—-]+\**\s*(?=\S)/g;
const DECISION_PROMPT =
  /^(?:should (?:I|we)|shall we|would you (?:prefer|rather)|do you (?:want|prefer))\b/i;
const ACTION =
  /^(?:ship|hold|wait|keep|move|use|start|stop|publish|release|merge|deploy|run|leave|drop|remove|replace|add|approve|decline|accept|reject)\b/i;
const CONDITION = /\b(?:if|unless|when|whenever|provided that)\b/i;
const CHECK_WHETHER = /\b(?:check|verify|confirm|see|find out)\s+whether\b/i;
const SENTENCE_BREAK = /(?<=[.!?])[*_\])"'”’]*\s+|\n[ \t]*\n/;
const RECOMMENDATION = /^[*_ ]*(?:I recommend\b|Recommendation:)/i;
const QUESTION_END = /\?[*_\])"'”’]*\s*$/;
const QUOTED_LINE = /^\s*[*_]*(?:“.*”|‘.*’|".*"|'.*')[*_]*\s*$/;
const OPENING_MARKS = /^[\s*_[("'“‘]+/;

function proseLines(question: string): string[] {
  const lines: string[] = [];
  let fence: string | undefined;
  let hasQuestion = false;
  for (const line of question.split(/\r\n?|\n/)) {
    const match = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
    const marker = match?.[1];
    const rest = match?.[2] ?? "";
    if (fence !== undefined) {
      if (marker?.startsWith(fence) && /^[ \t]*$/.test(rest)) fence = undefined;
    } else if (marker !== undefined && (marker[0] !== "`" || !rest.includes("`"))) {
      fence = marker;
      lines.push("");
    } else if (/^ {0,3}>/.test(line) || (hasQuestion && QUOTED_LINE.test(line))) {
      lines.push("");
    } else {
      lines.push(line);
      if (QUESTION_END.test(line)) hasQuestion = true;
    }
  }
  return lines;
}

function isListPrompt(text: string): boolean {
  if (CHOICE_QUESTION.test(text)) return true;
  const lead = OPTION_LEAD.exec(text);
  return lead !== null && /^[*_\])"'”’\s]*$/.test(text.slice(lead[0].length));
}

/** A list needs a choice prompt. Bullets by themselves can be background facts. */
function offersChoiceList(lines: readonly string[]): boolean {
  let lead = "";
  let items = 0;
  let blank = true;
  for (const line of lines) {
    const text = line.trim();
    if (text === "") {
      blank = true;
      continue;
    }
    if (LIST_ITEM.test(line)) {
      if (++items === 2) {
        const sentences = lead.split(SENTENCE_BREAK);
        const last = sentences.at(-1) ?? "";
        if (isListPrompt(last)) return true;
        for (let index = sentences.length - 1; index > 0; index--) {
          const sentence = sentences[index] ?? "";
          if (QUESTION_END.test(sentence)) break;
          if (RECOMMENDATION.test(sentence)) {
            if (isListPrompt(sentences[index - 1] ?? "")) return true;
            break;
          }
        }
      }
    } else if (items === 0 || !/^\s/.test(line)) {
      lead = items !== 0 || (blank && !RECOMMENDATION.test(text)) ? text : `${lead} ${text}`;
      items = 0;
    }
    blank = false;
  }
  return false;
}

/** Only read alternatives from the decision clause, not from a condition introducing it. */
function decisionClause(sentence: string): string | undefined {
  if (DECISION_PROMPT.test(sentence)) return sentence;
  for (const separator of sentence.matchAll(/[,:;][*_]*\s+/g)) {
    const start = separator.index + separator[0].length;
    const clause = sentence.slice(start).replace(OPENING_MARKS, "");
    if (DECISION_PROMPT.test(clause)) return clause;
    if (
      separator[0][0] === ":" &&
      CHOICE_QUESTION.test(sentence.slice(0, start)) &&
      ACTION.test(clause)
    ) {
      return clause;
    }
  }
  return ACTION.test(sentence) ? sentence : undefined;
}

function offersChoices(text: string): boolean {
  const lines = proseLines(text);
  if (offersChoiceList(lines)) return true;
  const question = lines.join("\n");
  const labels = new Set<string>();
  for (const match of question.matchAll(LABEL)) {
    const label = match[1] ?? match[2];
    if (label !== undefined) labels.add(label);
    if (labels.size === 2) return true;
  }
  for (const part of question.split(SENTENCE_BREAK)) {
    const sentence = part.replace(OPENING_MARKS, "");
    const lead = OPTION_LEAD.exec(sentence);
    if (lead === null && !QUESTION_END.test(part)) continue;
    const clause = lead === null ? decisionClause(sentence) : sentence.slice(lead[0].length);
    if (clause === undefined) continue;
    for (const or of clause.matchAll(/\s+or\s+[*_`"'“‘]*(?!not\b)(?=\w|#\w)/gi)) {
      if (lead !== null) return true;
      const left = clause.slice(0, or.index);
      const rightIsAction = ACTION.test(clause.slice(or.index + or[0].length));
      // A condition or a check can join inputs with "or" without offering a different action.
      if (
        (CONDITION.test(left) || CHECK_WHETHER.test(left)) &&
        !(left.endsWith(",") && rightIsAction)
      ) {
        continue;
      }
      if (DECISION_PROMPT.test(clause) || rightIsAction) return true;
    }
  }
  return false;
}

/** This checks what the command was given, not the question the server stores after adding links. */
export function askInputProblem({
  question,
  options,
}: Record<string, unknown>): string | undefined {
  if (typeof question !== "string") return undefined;
  if (question.length > DISPATCH_ASK_QUESTION_MAX_UNITS) {
    return `The question is ${question.length} UTF-16 units. Shorten it to ${DISPATCH_ASK_QUESTION_MAX_UNITS} or fewer. Link supporting details instead.`;
  }
  if (
    (options === undefined || (Array.isArray(options) && options.length === 0)) &&
    offersChoices(question)
  ) {
    return "The question offers choices without selectable options. Give each choice its own --option.";
  }
  return undefined;
}
