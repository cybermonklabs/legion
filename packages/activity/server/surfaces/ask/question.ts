import * as chrono from "chrono-node";
import type { Scope, Selection } from "../../../shared/contract";
import { HttpError } from "../../http";

export type Period = { phrase: string } & (
  | { hours: number; part?: true }
  | { from: number; to: number; week?: true }
  | { vague: true }
);

export type ParsedQuestion = {
  text: string;
  /** Every issue key the question names. */
  named: string[];
  /** Keys named after a word such as "on" or "under", in a clause with no negation: Ask reads these. */
  focus: string[];
  /** Keys in a clause that negates, compares or limits: Ask cannot tell which issues to read. */
  unclear: string[];
  /** Keys named any other way; allowed only when they are selected roots. */
  neutral: string[];
  scope: {
    phrase: string;
    negated: boolean;
    target: { kind: "all" } | { kind: "project"; project: string };
  }[];
  periods: Period[];
  /** The issue of a recognized one-issue question ("Why is X stuck?"), answered by investigation. */
  shape: string | null;
  experiments: string[];
  experiment: boolean;
  /** Tokens shaped like issue keys whose project the snapshot does not hold, such as "ENG-12". */
  foreign: string[];
  projects: string[];
  sessions: string[];
  sessionQuestion: boolean;
  /** The host named with a session, as in "session X on host-b". */
  sessionHost: string | null;
};

const hourMs = 3_600_000;
const dayMs = 24 * hourMs;
const toleranceMs = 60_000;
const weekHours = 168;
const numbers: Record<string, number> = {
  a: 1,
  an: 1,
  one: 1,
  two: 2,
  three: 3,
  four: 4,
  five: 5,
  six: 6,
  seven: 7,
  eight: 8,
  nine: 9,
  ten: 10,
  twelve: 12,
  fourteen: 14,
  thirty: 30,
};
const unitHours: Record<string, number> = {
  sec: 1 / 3600,
  second: 1 / 3600,
  m: 1 / 60,
  min: 1 / 60,
  minute: 1 / 60,
  h: 1,
  hour: 1,
  d: 24,
  day: 24,
  w: 168,
  week: 168,
  month: 720,
};
const weekdays = ["sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"];
const monthNames = [
  ["january", "jan"],
  ["february", "feb"],
  ["march", "mar"],
  ["april", "apr"],
  ["may", "may"],
  ["june", "jun"],
  ["july", "jul"],
  ["august", "aug"],
  ["september", "sep"],
  ["october", "oct"],
  ["november", "nov"],
  ["december", "dec"],
];
const monthWord = `(${monthNames.flat().join("|")}|sept)`;

const issueToken = /\b([A-Za-z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)*)-([1-9]\d*)\b(?![.]\d)/g;
const sessionToken = /\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/gi;
// Any word, a hyphen and a number reads as an issue key ("ENG-12", "eng-12"). One that is not an
// issue of the snapshot is refused rather than ignored, so the answer never silently covers the
// selection instead. Version names such as "UTF-8" and words such as "smokecheck-2" are refused too.
const keyShaped = /\b[A-Za-z][A-Za-z0-9]*-[1-9]\d*\b(?![.-]\d)/g;
const experimentWord = /[A-Za-z0-9_][A-Za-z0-9_-]*/g;
// A negation reverses a scope request only when it governs the phrase directly, as in "not
// across all projects" or "do not select all projects"; "not blocked across all projects" filters.
const negation =
  /\b(?:not|never|rather than|instead of|without)\s+(?:(?:select|selecting|use|using|count|counting|include|including|read|reading)\s+)?$/i;
// Ask reads a named issue only after one of these words. Any other use of an issue key is refused
// unless the key is a selected root, so a wording Ask does not know cannot make it read the wrong
// issues.
const asksAbout =
  /\b(?:on|under|below|beneath|in|within|for|about|of|to|regarding|concerning|investigate|investigating)\s+(?:the\s+)?(?:issue\s+)?$/i;
// A clause with one of these words may leave a named issue out, compare it, relate it to other
// issues, or limit the read.
const negative =
  /\b(?:\w*n['’]t|(?:did|do|does|is|are|was|were|has|have|had|ca|wo|would|should|could|must|need)nt|cannot|not|no|never|none|nor|neither|without|w\/o|wo|except\w*|exc|exception|excl\w*|omit\w*|skip\w*|besides?|apart|aside|others?|minus|net|unless|ignor\w*|disregard\w*|leav\w*|left|but|beyond|outside|remov\w*|drop\w*|less|only|just|rest|compar\w*|versus|vs|sans|discount\w*|barr\w*|bar|save|short|unrelated|addition|regardless|independent\w*|free|lieu|instead|place|rather|unlike|than|siblings?|parents?|ancestors?|epics?|roots?|origin\w*|spun|response|repl(?:y|ies)|projects?|similar|like|next|near|depend\w*|block\w*|related|duplicat\w*|plus|also|too|either|whether)\b/i;
const listedAfter = /^\s*(?:,\s*(?:and\s+|or\s+)?|and\s+|or\s+)$/i;
// The host after a session ID: "on host H", or "on H" when H is not an article. An issue key there
// names the issue, not a host; parseQuestion checks that against the snapshot's projects.
const sessionWithHost =
  /\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\s+on\s+(host\s+)?(?!(?:the|a|an|this|that|issue)\b)([A-Za-z0-9][A-Za-z0-9._-]*)/i;
const namedSessionQuestion =
  /^(?:what did|show(?: me)? what) session (\S+)(?: on (?:host )?([A-Za-z0-9][A-Za-z0-9._-]*))? (?:do|did|work on)[.!?]?$/i;
const allProjects =
  /\b(?:(?:across|among|in|within|for|over|from)\s+(?:all|every|any)\s+(?:of\s+)?(?:the\s+)?(?:other\s+)?(?:projects?|teams?|trees?|orgs?|organi[sz]ations?|repos?|repositor(?:y|ies))|(?:all|every)\s+(?:of\s+the\s+)?projects|across\s+projects|(?:in|from|for)\s+another\s+(?:project|tree|team)|fleet[- ]wide|across\s+(?:the\s+)?(?:entire\s+|whole\s+)?fleet|(?:the\s+)?(?:entire|whole|full|complete)\s+(?:fleet|store|database|org|organi[sz]ation|company|read\s+model|snapshot|data\s*set)|across\s+(?:the\s+)?(?:org|organi[sz]ation|company)|across\s+all\s+of\s+\w+|in\s+the\s+(?:database|store|read\s+model|snapshot|data\s*set|data)|(?:outside|beyond|not\s+in)\s+(?:of\s+)?(?:the|this|these|those|its|their|my|our)\s+(?:selected\s+|chosen\s+)?(?:trees?|selection|scope|roots?|issues?)|(?:ignor\w*|disregard\w*|regardless\s+of|without)\s+(?:the\s+)?(?:selection|scope|selected\s+(?:trees?|roots?|issues?))|not\s+(?:just|only)\s+(?:in\s+)?(?:the|this|these)\s+(?:selection|trees?|scope)|unselected|unscoped|non-?selected|out[- ]of[- ]scope|globally|everywhere|(?:company|org|organization)[- ]wide)\b/gi;
// Lower case and plural only: "the OTHER project" names a project called OTHER.
const otherProjects =
  /\b(?:in|across|from|among|including)\s+(?:the\s+)?other\s+(?:projects|trees|teams)\b/g;
// A project name in lower case counts after a preposition or before a word such as "team"
// ("in starling", "the willow team"); elsewhere a common word that is also a project name is prose.
const projectContext = [
  /\b(?:in|for|from|across|within|of|does|do|at|on|under|below|beneath|about)\s+(?:the\s+)?([A-Za-z][A-Za-z0-9-]*)\b(?!-\d)/gi,
  /\b([A-Za-z][A-Za-z0-9]*)['’]s\b/gi,
  /\b([A-Za-z][A-Za-z0-9-]*)\s+(?:team|tree|board|space|repo|area)s?\b/gi,
];
// The word "project" marks a project name in any case; a bare name counts only in capitals.
const projectPhrases = [
  /\b(?:in|for|across|within|of|from|on)\s+(?:the\s+)?([A-Za-z][A-Za-z0-9-]*)(?:'s)?\s+project\b/gi,
  /\b(?:the\s+)?([A-Za-z][A-Za-z0-9-]*)(?:'s)?\s+project(?:'s)?\b/gi,
  /\bproject\s+([A-Za-z][A-Za-z0-9-]*)\b/gi,
];
// A project key written as a whole word, in any case ("starling", "lab-related"); an issue key is not.
const projectToken = /(?<![A-Za-z0-9])([A-Za-z][A-Za-z0-9]*)(?![A-Za-z0-9])(?!-\d)/g;
const rolling =
  /\b(?:last|past|trailing|recent)\s+(?:(\d+|a|an|one|two|three|four|five|six|seven|eight|nine|ten|twelve|fourteen|thirty)\s*)?(secs?|seconds?|m|mins?|minutes?|h|hours?|hrs?|d|days?|w|weeks?|fortnights?|months?)\b/i;
const vague =
  /\b(?:(?:last|past|previous|recent)\s+(?:few|several|couple(?: of)?|many)\s+(?:minutes|hours|days|weeks|months)|(?:minutes?|hours?|days?|weeks?|months?)\s+or\s+(?:\d+|two|three|four|five|so|more|less)|(?:minutes?|hours?|days?|weeks?|months?)\s*(?:plus|\+|and\s+(?:change|more|up))|last night|this morning|this afternoon|this evening|(?:over|during|on|at)?\s*(?:the|this|last)\s+weekend)\b/i;
const relativeDuration =
  /\b(?:(?:within|during|over|in)\s+(?:the\s+)?(?:next\s+)?(?:\d+(?:\.\d+)?|a|an|one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\s+(?:seconds?|minutes?|hours?|days?|weeks?)|(?:this\s+(?:second|minute|hour|day)|(?:these|those|previous|prior|preceding|earlier|next|coming|following|upcoming)\s+(?:(?:\d+|a\s+few|two|three)\s+)?(?:seconds?|minutes?|hours?|days?|weeks?))|(?:seconds?|minutes?|hours?|days?|weeks?)\s+(?:before|after|earlier|prior|later|ago|back|ahead))\b/i;
// Named periods that the rules above and chrono-node miss. Each names a span outside the URL's
// window, so Ask refuses it rather than answer over the selected window.
// "previous", "prior" and "preceding" name the span before another one, not the selected window.
const namedPeriod =
  /\b(?:q[1-4]|h[12]|(?:last|this|previous|current|next)\s+(?:sprint|quarter|half)|christmas|xmas|new\s+year'?s?(?:\s+(?:eve|day))?|boxing\s+day|thanksgiving|easter|(?:the|over|during)\s+(?:the\s+)?holidays?|eod|eow|eom|eoy|end\s+of\s+(?:the\s+)?(?:day|week|month|year|quarter)|week\s+\d{1,2}|(?:after|before|since|until|at)\s+(?:lunch|midnight|dinner|breakfast)|overnight|since\s+then|(?:on|since|from|until|till|before|after|by)\s+(?:the\s+)?\d{1,2}(?:st|nd|rd|th)|(?:previous|prior|last|next|following|other)\s+windows?|window\s+(?:before|after)|(?:before|after|outside)\s+(?:the|this)\s+window|(?:\d+|a|an|one|two|three|seven)\s+(?:minutes?|hours?|days?|weeks?|months?)\s+(?:before|after|earlier|prior|later|ago|back|ahead)|(?:next|coming|following|upcoming)\s+(?:\d+\s+)?(?:minutes?|hours?|days?|weeks?|months?)|(?:previous|prior|preceding|earlier)\s+(?:\d+\s+|one\s+|two\s+|few\s+)?(?:minutes?|hours?|days?|weeks?|months?|periods?|windows?|fortnights?)|(?:one|period|window|time|span|day|week)\s+before\s+(?:it|that|this))\b/i;
const yearOnly = /\b(in|during|since|for|throughout)\s+((?:19|20)\d{2})\b/i;
const weekdayOnly = /\b(on|last)\s+(sunday|monday|tuesday|wednesday|thursday|friday|saturday)\b/i;
// "the last hour of the window" narrows inside the selected window; it does not name another one.
const insideWindow =
  /^\s+of\s+(?:the\s+)?(?:selected\s+)?(?:window|period|selection|range|time)\b/i;
// Phrases that name the selected window itself; they are removed before the time-word check.
const windowPhrase =
  /\b(?:during|in|within|over|throughout|across|for|of|inside)\s+(?:the|this)\s+(?:selected\s+)?(?:window|selection|range)\b/gi;
const durationUnit = "(?:seconds?|minutes?|hours?|days?|weeks?)";
const durationUnitForm = new RegExp(
  [
    `\\b(?:how\\s+many|number\\s+of)\\s+${durationUnit}\\b`,
    `\\b${durationUnit}\\b(?=\\s+of\\s+\\p{L})`,
    `\\bin\\s+${durationUnit}\\b(?=\\s*(?:\\p{P}|$))`,
    `\\bper\\s+${durationUnit}\\b`,
  ].join("|"),
  "giu"
);
// A closed set of words that name or move a span of time. Any of them left after the recognized
// periods means the question may ask about a span other than the window, so it is refused. A bare
// year counts too; an issue key's or a pull request's number is not a year.
const timeWord = new RegExp(
  `\\b(?:before|after|earlier|later|previous|prior|preceding|following|since|until|till|ago|recent|recently|lately|beforehand|afterwards?|run-?up|lead-?up|previously|past|ahead|while\\s+(?:back|ago)|ytd|mtd|qtd|wtd|\\d+[a-z]+|\\d+\\s+(?:wks?|mos?|yrs?|hrs?|mins?|secs?)|predat\\w*|postdat\\w*|antedat\\w*|preced\\w*|and\\s+a\\s+bit|or\\s+so|give\\s+or\\s+take|(?:last|next|other)\\s+(?:one|window|period|time|span)|ever|historic(?:al|ally)?|history|to\\s+date|so\\s+far|thus\\s+far|all[- ]time|beginning|any\\s+(?:point|time|moment)|back\\s+then|always|lifetime|originally|today|tonight|yesterday|tomorrow|now|currently|${durationUnit}|hourly|hrs?|wks?|mos|yrs?|mins?|secs?|daily|weekly|fortnights?|months?|monthly|years?|yearly|annual|annually|quarters?|decades?|weekends?|mornings?|afternoons?|evenings?|nights?|overnight|noon|midnight|breakfast|brunch|lunch|dinner|sprints?|releases?|deploys?|deployments?|holidays?|christmas|xmas|easter|thanksgiving|halloween|hanukkah|chanukah|passover|ramadan|eid|diwali|kwanzaa|half|${monthNames
    .flat()
    .filter((name) => name !== "may")
    .join(
      "|"
    )}|sept|sunday|monday|tuesday|wednesday|thursday|friday|saturday)\\b|(?<![-#.\\w])(?:19|20)\\d{2}(?!-|\\.\\d|\\w)`,
  "i"
);
const capitalMay = /\bMay\b/;
const pullNumber = /(?:pull\s+requests?|prs?)\s*(?:number\s*|#)\s*\d+/gi;
// A closed set of words that widen a question beyond the selection ("overall", "the rest",
// "each project", "the team", "in Dispatch"). A match inside an all-projects phrase is left to
// that phrase and its negation. "Dispatch" alone names a data source, so only "in Dispatch" counts.
const scopeWord =
  /\b(?:[a-z]+-?wide|unlinked|unattached|untied|orphan\w*|issueless|free-?floating|(?:no|not|never|without|zero|none|lack\w*|missing)(?:\W+\w+){0,3}?\W+(?:issues?|tied|attached|assigned|connected|linked(?!\W+(?:pull|prs?)\b))|overall|totals?|altogether|exist(?:s|ing|ed|ence)?|everywhere|anywhere|elsewhere|everyone|everybody|anyone|anybody|company|companies|orgs?|organi[sz]ations?|enterprise|global|globally|entire|whole|full|store|database|legion|siblings?|others?|another|rest|remaining|unselected|external|wider|broader|board|universe|worldwide|regardless|irrespective|projects|(?:each|every|any|per|by)\s+project|teams?|tracker|(?:in|across|throughout|from)\s+(?:all\s+of\s+)?dispatch|beyond|outside|not\s+in\s+(?:the\s+)?scope|out\s+of\s+scope|neighbou?r\w*|adjacent|unrelated|(?:parent|related|nearby|upstream|downstream)\s+trees?)\b/gi;
// One-issue questions that Ask answers with the verified investigation, each only as the whole
// question: "Why is X stuck?", "What is X waiting on?", "What happened on X?", "Is X done?",
// "Where is X?", "Investigate X.", "Since when is X stuck?", "How long has X been waiting?", each
// optionally followed by "this week", which the period check holds to the selected window.
const oneIssueShape =
  /^(?:why\s+is\s+(\S+)\s+stuck|what\s+is\s+(\S+)\s+waiting\s+on|what\s+happened\s+on\s+(?:the\s+issue\s+)?(\S+?)|is\s+(\S+)\s+done|where\s+is\s+(\S+?)|investigate\s+(?:the\s+)?(?:issue\s+)?(\S+?)|since\s+when\s+(?:is|has)\s+(\S+)\s+(?:been\s+)?(?:stuck|waiting|blocked|open)|how\s+long\s+has\s+(\S+)\s+been\s+(?:stuck|waiting|blocked|open))(?:\s+this\s+week)?\s*[.?!]?$/i;
const sinceWhen = /\bsince\s+when\b/gi;
// A project name and a number written apart ("DEMO 16", "DEMO16", "demo_16") is read as the key.
const keyVariant = /\b([A-Za-z]+)[\s_/.]*([1-9]\d*)\b/g;
// Other spellings that may name an issue: an unknown upper-case prefix and a number, or "issue 12".
const otherKeyWording =
  /\b(?:[A-Z]{2,}[A-Z0-9]*[\s_/.]+[1-9]\d*|[A-Z]{2,}\d{2,}|(?:issues?|tickets?|stor(?:y|ies)|tasks?|bugs?|epics?)\s+(?:(?:numbered|number|no\.?|num\.?)\s*)?#?[1-9]\d*|[A-Za-z][A-Za-z0-9]*-0\d+)\b/g;
// "number 16" or "the one numbered 16" may name an issue; after "pull request" it names a pull request.
const numberedWording = /\b(?:numbered|number|no\.|num\.?)\s*#?[1-9]\d*\b/gi;
const isoDate = /\b(since|from|on|after)?\s*(\d{4}-\d{2}-\d{2})\b/i;
const monthDate = new RegExp(
  `\\b(since|from|on|after)?\\s*${monthWord}\\.?\\s+(\\d{1,2})(?:st|nd|rd|th)?(?:,?\\s+(\\d{4}))?\\b`,
  "i"
);
const monthOnly = new RegExp(
  `\\b(in|during|since|for|throughout)\\s+${monthWord}\\b(?:\\s+(\\d{4}))?`,
  "i"
);
// A project name followed by "issues" counts in any case ("Starling issues"); this fails toward a
// refusal when a word is also a project name.
const projectWork = /\b([A-Za-z][A-Za-z0-9-]*)\s+(?:issues?|tickets?|work|tasks?)\b/g;

function monthIndex(word: string): number {
  const lower = word.toLowerCase();
  return monthNames.findIndex((names) => names.includes(lower === "sept" ? "sep" : lower));
}

/** "may" is a verb more often than a date, so only "May" counts as the month. */
function isMonth(word: string): boolean {
  return word.toLowerCase() !== "may" || word[0] === "M";
}

function before(text: string, index: number) {
  return text.slice(Math.max(0, index - 40), index);
}

/** The sentence around a match. A comma does not end it, so "Excluding X, how many …" and "…
 * under X, Y and the rest" are judged as one statement. */
function clauseAround(text: string, start: number, end: number) {
  const marks = [".", ";", "?", "!"];
  const from = Math.max(...marks.map((mark) => text.lastIndexOf(mark, start - 1)));
  const ends = marks.map((mark) => text.indexOf(mark, end)).filter((index) => index >= 0);
  return text.slice(from + 1, ends.length ? Math.min(...ends) : text.length);
}

function utcMidnight(ms: number) {
  const date = new Date(ms);
  return Date.UTC(date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate());
}

function blank(text: string, at: number, length: number) {
  return `${text.slice(0, at)}${" ".repeat(length)}${text.slice(at + length)}`;
}

/** Every period the question names. Each found phrase is blanked before the next search, so a
 * second period cannot hide behind the first. Any time word left after that names a span Ask
 * cannot place ("before that", "ninety days"), so it is refused too. */
function periodsOf(question: string, now: number): Period[] {
  let text = question;
  const found: Period[] = [];
  for (let round = 0; round < 64; round++) {
    const next = periodOf(text, now);
    if (!next) break;
    found.push(next);
    const at = text.toLowerCase().indexOf(next.phrase.toLowerCase());
    if (at < 0) break;
    text = blank(text, at, next.phrase.length);
  }
  const rest = text
    .replace(windowPhrase, (phrase) => " ".repeat(phrase.length))
    .replace(oneIssueShape.test(question.trim()) ? sinceWhen : /(?!)/g, (phrase) =>
      " ".repeat(phrase.length)
    )
    .replace(pullNumber, (phrase) => " ".repeat(phrase.length))
    .replace(durationUnitForm, (phrase) => " ".repeat(phrase.length));
  const left = timeWord.exec(rest) ?? capitalMay.exec(rest);
  if (left) found.push({ phrase: left[0], vague: true });
  return found;
}

function periodOf(text: string, now: number): Period | null {
  const lower = text.toLowerCase();
  const vaguePeriod = vague.exec(text) ?? namedPeriod.exec(text) ?? relativeDuration.exec(text);
  if (vaguePeriod) return { phrase: vaguePeriod[0].trim(), vague: true };
  const window = rolling.exec(text);
  if (window) {
    const [phrase, amount, unit = ""] = window;
    const count = amount === undefined ? 1 : (numbers[amount.toLowerCase()] ?? Number(amount));
    const key = unit.toLowerCase().replace(/s$/, "").replace(/^hr$/, "h");
    const hours =
      count * (key === "fortnight" ? 336 : (unitHours[key] ?? unitHours[key[0] ?? ""] ?? 0));
    // "the last hour of the window" is a part of the selected window, checked to fit inside it.
    const tail = insideWindow.exec(text.slice(window.index + phrase.length));
    return tail ? { phrase: phrase + tail[0], hours, part: true } : { phrase, hours };
  }
  const midnight = utcMidnight(now);
  if (/\btoday\b/.test(lower)) return { phrase: "today", from: midnight, to: now };
  if (/\bsince yesterday\b/.test(lower))
    return { phrase: "since yesterday", from: midnight - dayMs, to: now };
  if (/\byesterday\b/.test(lower))
    return { phrase: "yesterday", from: midnight - dayMs, to: midnight };
  const monday = midnight - ((new Date(now).getUTCDay() + 6) % 7) * dayMs;
  if (/\bthis week\b/.test(lower))
    return { phrase: "this week", from: monday, to: now, week: true };
  if (/\bthis month\b/.test(lower)) {
    const day = new Date(now);
    return {
      phrase: "this month",
      from: Date.UTC(day.getUTCFullYear(), day.getUTCMonth(), 1),
      to: now,
    };
  }
  const since =
    /\bsince\s+(last\s+)?(sunday|monday|tuesday|wednesday|thursday|friday|saturday)\b/.exec(lower);
  if (since?.[2]) {
    const back = (new Date(now).getUTCDay() - weekdays.indexOf(since[2]) + 7) % 7;
    const days = since[1] && back === 0 ? 7 : back;
    return { phrase: since[0], from: midnight - days * dayMs, to: now };
  }
  const weekday = weekdayOnly.exec(lower);
  if (weekday?.[2]) {
    const back = (new Date(now).getUTCDay() - weekdays.indexOf(weekday[2]) + 7) % 7;
    const start = midnight - (weekday[1] === "last" && back === 0 ? 7 : back) * dayMs;
    return { phrase: weekday[0], from: start, to: Math.min(start + dayMs, now) };
  }
  const date = isoDate.exec(text);
  const found = monthDate.exec(text);
  const named = found?.[2] && isMonth(found[2]) ? found : null;
  let start: number | undefined;
  let lead: string | undefined;
  let phrase = "";
  if (date?.[2]) {
    start = Date.parse(`${date[2]}T00:00:00.000Z`);
    [phrase, lead] = [date[0].trim(), date[1]];
  } else if (named?.[2] && named[3]) {
    const month = monthIndex(named[2]);
    const year = named[4] ? Number(named[4]) : new Date(now).getUTCFullYear();
    start = Date.UTC(year, month, Number(named[3]));
    if (!named[4] && start > now) start = Date.UTC(year - 1, month, Number(named[3]));
    [phrase, lead] = [named[0].trim(), named[1]];
  }
  if (start !== undefined && Number.isFinite(start)) {
    const open = lead !== undefined && /since|from|after/i.test(lead);
    return { phrase, from: start, to: open ? now : start + dayMs };
  }
  // After "in", "during" or "since", even "may" is the month.
  const whole = monthOnly.exec(text);
  if (whole?.[2]) {
    const month = monthIndex(whole[2]);
    const today = new Date(now);
    let year = whole[3] ? Number(whole[3]) : today.getUTCFullYear();
    if (!whole[3] && Date.UTC(year, month, 1) > now) year--;
    const from = Date.UTC(year, month, 1);
    const end = Date.UTC(year, month + 1, 1);
    const open = /since/i.test(whole[1] ?? "");
    return { phrase: whole[0], from, to: open || end > now ? now : end };
  }
  const year = yearOnly.exec(text);
  if (year?.[2]) {
    const from = Date.UTC(Number(year[2]), 0, 1);
    const end = Date.UTC(Number(year[2]) + 1, 0, 1);
    const open = /since/i.test(year[1] ?? "");
    return { phrase: year[0], from, to: open || end > now ? now : end };
  }
  // Any other date or time the question names cannot be matched to the window, so it is refused.
  const other = chrono
    .parse(text, { instant: new Date(now), timezone: 0 }, { forwardDate: false })
    .find(({ text: found }) => !/^may\b/.test(found));
  return other ? { phrase: other.text, vague: true } : null;
}

/** `exists` returns the keys the snapshot holds. A key written in lower case counts only when it
 * exists, so "smokecheck-2" or "zipdemo-1" in prose is not taken for an issue. */
export function parseQuestion(
  question: string,
  projects: ReadonlySet<string>,
  now: number,
  exists: (keys: string[]) => string[] = (keys) => keys,
  scopeNames: readonly string[] = configuredScopeNames(process.env),
  options?: { findExperiments?: (words: string[]) => string[]; experimentIds?: readonly string[] }
): ParsedQuestion {
  // Other hyphens and "DEMO 16" or "DEMO16" are normalized so a key written that way is still
  // checked, and an abbreviation's dot ("excl. X") must not end the sentence that holds the key.
  const normalized = question.trim().replace(/[\u2010-\u2015\u2212]/g, "-");
  const text = normalized
    .replace(/\b(excl|incl|esp|approx|vs|etc|resp|wrt)\./gi, "$1")
    .replace(keyVariant, (whole, prefix: string, number: string) =>
      projects.has(prefix.toUpperCase()) ? `${prefix}-${number}` : whole
    );
  const sessionShape = namedSessionQuestion.exec(options?.experimentIds ? normalized : text);
  const namedSession = options?.experimentIds ? sessionShape : null;
  const prose = namedSession ? "" : text;
  const tokens = [...prose.matchAll(issueToken)].filter(([, prefix = ""]) =>
    projects.has(prefix.toUpperCase())
  );
  const loose = tokens.map(([token]) => token).filter((token) => token !== token.toUpperCase());
  const real = new Set(loose.length ? exists(loose.map((token) => token.toUpperCase())) : []);
  const named: string[] = [];
  const focus: string[] = [];
  const unclear: string[] = [];
  const neutral: string[] = [];
  let previous: { end: number; focus: boolean } | undefined;
  for (const match of tokens) {
    const key = match[0].toUpperCase();
    if (match[0] !== key && !real.has(key)) continue;
    const end = match.index + match[0].length;
    const listed =
      previous?.focus === true && listedAfter.test(text.slice(previous.end, match.index));
    // An issue key's prefix can spell a negative word ("NEXT-3"), so keys are removed first.
    const kind = negative.test(clauseAround(text, match.index, end).replace(issueToken, " "))
      ? unclear
      : asksAbout.test(before(text, match.index)) || listed
        ? focus
        : neutral;
    if (!kind.includes(key)) kind.push(key);
    if (!named.includes(key)) named.push(key);
    previous = { end, focus: kind === focus };
  }
  // A recognized one-issue question reads exactly its issue; the sentence holds nothing else.
  const shaped = oneIssueShape.exec(prose);
  const shapeKey = shaped?.slice(1).find((group) => group !== undefined) ?? null;
  const shape =
    shapeKey !== null && recognized(shapeKey, projects, real, tokens)
      ? shapeKey.toUpperCase()
      : null;
  if (shape) {
    focus.splice(0, focus.length, shape);
    unclear.length = 0;
    neutral.length = 0;
  }

  const session = sessionWithHost.exec(prose);
  const hostWord = session?.[2] ?? null;
  const hostIsKey =
    hostWord !== null && !session?.[1] && recognized(hostWord, projects, real, tokens);
  const sessionHost = namedSession?.[2] ?? (hostIsKey ? null : hostWord);
  // The named session's host is not a scope word, even when it is one ("on company"): it is
  // blanked where the question names it, and only there.
  const scopeText =
    session && sessionHost
      ? blank(prose, session.index + session[0].length - sessionHost.length, sessionHost.length)
      : prose;

  const scope: ParsedQuestion["scope"] = [];
  const phrases: [number, number][] = [];
  const names = scopeNames.length
    ? new RegExp(`\\b(?:${scopeNames.map(escapeRegExp).join("|")})\\b`, "gi")
    : undefined;
  const words: RegExp[] = names ? [scopeWord, names] : [scopeWord];
  for (const pattern of [allProjects, otherProjects, ...words])
    for (const match of scopeText.matchAll(pattern)) {
      const end = match.index + match[0].length;
      if (words.includes(pattern) && phrases.some(([from, to]) => match.index < to && end > from))
        continue;
      if (!words.includes(pattern)) phrases.push([match.index, end]);
      scope.push({
        phrase: match[0],
        negated: !words.includes(pattern) && negation.test(before(scopeText, match.index)),
        target: { kind: "all" },
      });
    }
  const seen = new Set<number>();
  for (const pattern of projectPhrases) {
    for (const match of prose.matchAll(pattern)) {
      const project = match[1]?.toUpperCase();
      if (!project || !projects.has(project) || seen.has(match.index)) continue;
      seen.add(match.index);
      scope.push({
        phrase: match[0],
        negated: negation.test(before(text, match.index)),
        target: { kind: "project", project },
      });
    }
  }
  const mentioned = new Set<string>();
  // "infra_team" and "the INFRAs" name the project too.
  for (const match of scopeText.matchAll(projectToken)) {
    const word = match[1]?.toUpperCase() ?? "";
    const project = [word, word.replace(/E?S$/, "")].find((name) => projects.has(name));
    if (project) mentioned.add(project);
  }
  for (const pattern of [projectWork, ...projectContext])
    for (const match of prose.matchAll(pattern)) {
      const project = match[1]?.toUpperCase();
      if (project && projects.has(project)) mentioned.add(project);
    }

  // Session IDs and the named host are not issue keys, so they are blanked before the key scan.
  const scanned = prose
    .replace(sessionToken, (id) => " ".repeat(id.length))
    .replace(sessionHost ? new RegExp(`\\b${escapeRegExp(sessionHost)}\\b`, "g") : /$^/, " ");
  const experiments =
    options?.findExperiments?.([...new Set(normalized.toLowerCase().match(experimentWord))]) ?? [];
  // An experiment ID can look like an issue key without naming one, so every selected or recorded
  // ID is blanked before the key scan. The period check keeps each ID, because a period may be the
  // ID itself ("today") or a phrase around it ("in may", "the last 7 days"). It blanks only an ID
  // that holds a shorter period inside it, such as the date in "exp-2025-01-01".
  const ids = new Set(
    [...experiments, ...(options?.experimentIds ?? [])].map((id) => id.toLowerCase())
  );
  const blankIds = (keep: (word: string) => boolean) =>
    scanned.replace(experimentWord, (word) =>
      ids.has(word.toLowerCase()) && !keep(word) ? " ".repeat(word.length) : word
    );
  const holdsShorterPeriod = (word: string) =>
    periodsOf(word, now).some(({ phrase }) => phrase.length < word.length);
  const keyScan = blankIds(() => false);
  const periodScan = blankIds((word) => !holdsShorterPeriod(word));
  const sessions = namedSession?.[1]
    ? [namedSession[1].toLowerCase()]
    : [...new Set([...text.matchAll(sessionToken)].map(([id]) => id.toLowerCase()))];
  return {
    text,
    named,
    focus: focus.filter((key) => !unclear.includes(key)),
    unclear,
    neutral: neutral.filter((key) => !unclear.includes(key) && !focus.includes(key)),
    scope,
    shape,
    experiments,
    experiment: /\bexperiments?\b/i.test(text),
    periods: periodsOf(periodScan, now),
    foreign: [
      ...new Set([
        ...[...keyScan.matchAll(/#\d+/g)]
          .filter(
            ({ index }) =>
              !/(?:pull\s+requests?|prs?)\s*(?:number\s*)?$/i.test(before(keyScan, index))
          )
          .map(([token]) => token),
        ...[...keyScan.matchAll(keyShaped)]
          .map(([token]) => token)
          .filter((token) => !recognized(token, projects, real, tokens)),
        ...[...keyScan.matchAll(numberedWording)]
          .filter(({ index }) => !/(?:pull\s+requests?|prs?)\s*$/i.test(before(keyScan, index)))
          .map(([token]) => token),
        ...[...keyScan.matchAll(otherKeyWording)]
          .map(([token]) => token)
          .filter((token) => !/^PRS?\b/i.test(token)),
      ]),
    ],
    projects: [...mentioned],
    sessions,
    sessionQuestion: sessions.length === 1 && sessionShape?.[1]?.toLowerCase() === sessions[0],
    sessionHost,
  };
}

/** Names the deployment refuses as scope words, such as its own company name, from
 * `ACTIVITY_ASK_SCOPE_NAMES` (comma-separated). The defaults above hold only common words; a
 * deployment's names are configuration, kept out of this public code. */
export function configuredScopeNames(env: Record<string, string | undefined>): string[] {
  return (env.ACTIVITY_ASK_SCOPE_NAMES ?? "")
    .split(",")
    .map((name) => name.trim())
    .filter(Boolean);
}

function escapeRegExp(text: string) {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Whether a key-shaped word is an issue key that the parse read: an upper-case key of a known
 * project, or a lower-case one that the snapshot holds. */
function recognized(
  word: string,
  projects: ReadonlySet<string>,
  real: ReadonlySet<string>,
  tokens: readonly RegExpMatchArray[]
) {
  const key = word.toUpperCase();
  const prefix = key.slice(0, key.lastIndexOf("-"));
  if (!projects.has(prefix)) return false;
  return word === key ? tokens.some(([token]) => token === word) : real.has(key);
}

function describeScope(scope: Scope) {
  return scope.kind === "roots"
    ? scope.roots.join(" + ")
    : scope.kind === "project"
      ? `the ${scope.project} project`
      : scope.kind === "experiments"
        ? `experiments ${scope.ids.join(", ")}`
        : "all projects";
}

function describeHours(ms: number) {
  const hours = Math.round(ms / hourMs);
  if (hours % 24 === 0 && hours >= 48) return `${hours / 24} days`;
  return `${hours} ${hours === 1 ? "hour" : "hours"}`;
}

/** What the question's checks read from the snapshot. The main process has none, so it checks
 * only what the words alone show; the question's process checks the rest. */
export type Snapshot = {
  issues(keys: string[]): string[];
  sessions(ids: string[]): string[];
  /** The end of the published data, in epoch milliseconds. */
  dataCut: number;
};

// The question may describe data to read. It cannot choose the population or period that holds it.
export function checkQuestion(
  parsed: ParsedQuestion,
  selection: Selection,
  snapshot?: Snapshot
): void {
  const { scope, window } = selection;
  const conflict = (message: string) =>
    new HttpError(409, "scope_conflict", `${message} Change the scope or edit the question.`);
  const outsideExperiment = parsed.experiments.find(
    (id) => scope.kind !== "experiments" || !scope.ids.includes(id)
  );
  if (outsideExperiment)
    throw conflict(
      `Experiment ${outsideExperiment} is not in the selected scope (${describeScope(scope)}).`
    );
  for (const request of parsed.scope) {
    const same =
      request.target.kind === "all"
        ? scope.kind === "all"
        : scope.kind === "project" && scope.project === request.target.project;
    if (request.negated ? same : !same)
      throw conflict(
        `The question says "${request.phrase}", but the selected scope is ${describeScope(scope)}.`
      );
  }
  if (parsed.experiment && scope.kind !== "experiments")
    throw conflict("Select experiments to ask a question about an experiment.");
  if (scope.kind === "experiments" && parsed.named.length)
    throw conflict(
      `${parsed.named.join(", ")} ${parsed.named.length === 1 ? "is" : "are"} not in the selected scope (${describeScope(scope)}).`
    );
  if (snapshot && parsed.foreign.length)
    throw conflict(
      `Ask does not support the wording "${parsed.foreign.join('", "')}". Write the key of an issue in the selection, with its hyphen, or select the issue as the scope.`
    );
  for (const period of parsed.periods) checkPeriod(period, window, snapshot);
  // A plain mention of selected roots reads the whole selection, which matches the question only
  // when it names every root and narrows to no issue ("Summarize X and Y" over roots X and Y).
  const roots = scope.kind === "roots" ? scope.roots : [];
  const everyRoot =
    parsed.focus.length === 0 &&
    parsed.neutral.length === roots.length &&
    roots.every((root) => parsed.neutral.includes(root));
  const unsure = [...parsed.unclear, ...(everyRoot ? [] : parsed.neutral)];
  if (unsure.length)
    throw conflict(
      `Ask cannot tell how the question uses ${unsure.join(", ")}. To ask about one issue, write "on ${unsure[0]}" or "under ${unsure[0]}" in a sentence with no other condition, or select it as the scope.`
    );
  const check = (names: string[], held: ((names: string[]) => string[]) | undefined) => {
    if (!names.length || !held) return [];
    const found = new Set(held(names));
    return names.filter((name) => !found.has(name));
  };
  const outside = check(parsed.named, snapshot?.issues);
  if (outside.length)
    throw conflict(
      `${outside.join(", ")} ${outside.length === 1 ? "is" : "are"} not in the selected scope (${describeScope(scope)}).`
    );
  // A project the question names matches only a selection of that whole project: under roots,
  // "DEMO issues" would count only the selected part of DEMO.
  const project = parsed.projects.find(
    (name) => scope.kind !== "project" || scope.project !== name
  );
  if (project)
    throw conflict(
      `The question names the ${project} project, but the selected scope is ${describeScope(scope)}.`
    );
  const unlinked = check(parsed.sessions, snapshot?.sessions);
  if (unlinked.length)
    throw conflict(
      scope.kind === "experiments"
        ? `Session ${unlinked.join(", ")} does not belong to the selected experiments during the window.`
        : `Session ${unlinked.join(", ")} is not linked to the selected issues during the window.`
    );
}

function checkPeriod(period: Period, window: Selection["window"], snapshot: Snapshot | undefined) {
  if ("vague" in period)
    throw new HttpError(
      409,
      "window_conflict",
      `The question asks for "${period.phrase}", which Ask cannot match to the selected window. Remove the period from the question, or change the window.`
    );
  // A rolling window ends at the snapshot's data cut, so only a rolling period of the same length
  // matches it. A fixed window matches a rolling period only when it also ends at the data cut.
  const from = "hours" in window ? 0 : Date.parse(window.from);
  const to = "hours" in window ? 0 : Date.parse(window.to);
  const windowHours = "hours" in window ? window.hours : (to - from) / hourMs;
  const atCut = snapshot === undefined || Math.abs(to - snapshot.dataCut) <= toleranceMs;
  const lastWeek =
    "week" in period &&
    period.week === true &&
    ("hours" in window
      ? window.hours === weekHours
      : Math.abs(to - from - weekHours * hourMs) <= toleranceMs && atCut);
  const matches =
    "week" in period && period.week === true
      ? lastWeek
      : "hours" in period && period.part
        ? period.hours <= windowHours + toleranceMs / hourMs
        : "hours" in window
          ? "hours" in period && period.hours === window.hours
          : "hours" in period
            ? Math.abs(to - from - period.hours * hourMs) <= toleranceMs && atCut
            : Math.abs(from - period.from) <= toleranceMs &&
              Math.abs(to - period.to) <= toleranceMs;
  if (!matches)
    throw new HttpError(
      409,
      "window_conflict",
      `The question asks for "${period.phrase}", but the selected window is ${
        "hours" in window
          ? `the ${describeHours(window.hours * hourMs)} before the latest data`
          : `${describeHours(Date.parse(window.to) - Date.parse(window.from))}, from ${window.from} to ${window.to}`
      }. Change the window or edit the question.`
    );
}
