import type { Scope, Selection } from "../../../shared/contract";
import { HttpError } from "../../http";

type Period = { phrase: string } & (
  | { hours: number }
  | { from: number; to: number }
  | { vague: true }
);

export type ParsedQuestion = {
  text: string;
  named: string[];
  excluded: string[];
  focus: string[];
  scope: {
    phrase: string;
    negated: boolean;
    target: { kind: "all" } | { kind: "project"; project: string };
  }[];
  whole: boolean;
  period: Period | null;
  projects: string[];
  sessions: string[];
};

const hourMs = 3_600_000;
const dayMs = 24 * hourMs;
const toleranceMs = 60_000;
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
const months = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];

const issueToken = /\b([A-Za-z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)*)-([1-9]\d*)\b(?![.]\d)/g;
const sessionToken = /\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/gi;
// Only a negation within two words of the phrase turns a scope request around.
const negation = /\b(?:not|never|don't|do not|without|rather than|instead of)\s+(?:\w+\s+){0,2}$/i;
const exclusion =
  /\b(?:except(?: for)?|excluding|without(?: counting)?|other than|but not|not counting|leaving out|leave out|apart from|aside from|besides|minus|ignoring|not)\s+(?:issue\s+)?$/i;
const notOnly = /\bnot\s+(?:only|just)\s+(?:issue\s+)?$/i;
const wholeSelection =
  /\b(?:all (?:the |of the )?issues|every issue|(?:whole|entire|full) (?:tree|trees|scope|selection)|in (?:the )?scope|rest of|other issues|across (?:the )?(?:tree|trees|selection|scope))\b/i;
const allProjects =
  /\b(?:(?:across|among|in|for|over|from)\s+(?:all|every)\s+(?:the\s+)?projects?|(?:all|every)\s+projects|fleet[- ]wide|across\s+(?:the\s+)?(?:entire\s+|whole\s+)?fleet|(?:the\s+)?(?:entire|whole)\s+fleet)\b/gi;
const projectPhrases = [
  /\b(?:in|for|across|within|of|from|on)\s+(?:the\s+)?([A-Za-z][A-Za-z0-9-]*?)(?:'s)?\s+project\b/gi,
  /\b(?:the\s+)?([A-Za-z][A-Za-z0-9-]*?)(?:'s)?\s+project(?:'s)?\b/gi,
  /\bproject\s+([A-Za-z][A-Za-z0-9-]*)\b/gi,
];
const rolling =
  /\b(?:last|past|previous)\s+(?:(\d+|a|an|one|two|three|four|five|six|seven|eight|nine|ten|twelve|fourteen|thirty)\s*)?(m|mins?|minutes?|h|hours?|hrs?|d|days?|w|weeks?|fortnights?|months?)\b/i;
const vague =
  /\b(?:(?:last|past|previous|recent)\s+(?:few|several|couple(?: of)?|many)\s+(?:minutes|hours|days|weeks|months)|last night|this morning|this afternoon|this evening)\b/i;
// "the last hour of the window" narrows inside the selected window; it does not name another one.
const insideWindow =
  /^\s+of\s+(?:the\s+)?(?:selected\s+)?(?:window|period|selection|range|time)\b/i;
const isoDate = /\b(since|from|on|after)?\s*(\d{4}-\d{2}-\d{2})\b/i;
const monthDate =
  /\b(since|from|on|after)?\s*(jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+(\d{1,2})(?:st|nd|rd|th)?(?:,?\s+(\d{4}))?\b/i;
const projectWork = /\b([A-Za-z][A-Za-z0-9-]*)\s+(?:issues?|tickets?|work|tasks?)\b/g;

function before(text: string, index: number) {
  return text.slice(Math.max(0, index - 40), index);
}

function utcMidnight(ms: number) {
  const date = new Date(ms);
  return Date.UTC(date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate());
}

function periodOf(text: string, now: number): Period | null {
  const lower = text.toLowerCase();
  const vaguePeriod = vague.exec(text);
  if (vaguePeriod) return { phrase: vaguePeriod[0], vague: true };
  const window = rolling.exec(text);
  if (window && !insideWindow.test(text.slice(window.index + window[0].length))) {
    const [phrase, amount, unit = ""] = window;
    const count = amount === undefined ? 1 : (numbers[amount.toLowerCase()] ?? Number(amount));
    const key = unit.toLowerCase().replace(/s$/, "").replace(/^hr$/, "h");
    const hours = key === "fortnight" ? 336 : (unitHours[key] ?? unitHours[key[0] ?? ""] ?? 0);
    return { phrase, hours: count * hours };
  }
  const midnight = utcMidnight(now);
  if (/\btoday\b/.test(lower)) return { phrase: "today", from: midnight, to: now };
  if (/\bsince yesterday\b/.test(lower))
    return { phrase: "since yesterday", from: midnight - dayMs, to: now };
  if (/\byesterday\b/.test(lower))
    return { phrase: "yesterday", from: midnight - dayMs, to: midnight };
  const monday = midnight - ((new Date(now).getUTCDay() + 6) % 7) * dayMs;
  if (/\bthis week\b/.test(lower)) return { phrase: "this week", from: monday, to: now };
  if (/\bthis month\b/.test(lower)) {
    const day = new Date(now);
    return {
      phrase: "this month",
      from: Date.UTC(day.getUTCFullYear(), day.getUTCMonth(), 1),
      to: now,
    };
  }
  const since = /\bsince\s+(sunday|monday|tuesday|wednesday|thursday|friday|saturday)\b/.exec(
    lower
  );
  if (since?.[1]) {
    const back = (new Date(now).getUTCDay() - weekdays.indexOf(since[1]) + 7) % 7;
    return { phrase: since[0], from: midnight - back * dayMs, to: now };
  }
  const date = isoDate.exec(text);
  const named = monthDate.exec(text);
  let start: number | undefined;
  let lead: string | undefined;
  let phrase = "";
  if (date?.[2]) {
    start = Date.parse(`${date[2]}T00:00:00.000Z`);
    [phrase, lead] = [date[0].trim(), date[1]];
  } else if (named?.[2] && named[3]) {
    const month = months.indexOf(named[2].toLowerCase());
    const year = named[4] ? Number(named[4]) : new Date(now).getUTCFullYear();
    start = Date.UTC(year, month, Number(named[3]));
    if (!named[4] && start > now) start = Date.UTC(year - 1, month, Number(named[3]));
    [phrase, lead] = [named[0].trim(), named[1]];
  }
  if (start !== undefined && Number.isFinite(start)) {
    const open = lead !== undefined && /since|from|after/i.test(lead);
    return { phrase, from: start, to: open ? now : start + dayMs };
  }
  return null;
}

/** `exists` returns the keys the snapshot holds. A key written in lower case counts only when it
 * exists, so "smoke-2" or "zlib-1" in prose is not taken for an issue. */
export function parseQuestion(
  question: string,
  projects: ReadonlySet<string>,
  now: number,
  exists: (keys: string[]) => string[] = (keys) => keys
): ParsedQuestion {
  const text = question.trim();
  const tokens = [...text.matchAll(issueToken)].filter(([, prefix = ""]) =>
    projects.has(prefix.toUpperCase())
  );
  const loose = tokens.map(([token]) => token).filter((token) => token !== token.toUpperCase());
  const real = new Set(loose.length ? exists(loose.map((token) => token.toUpperCase())) : []);
  const named: string[] = [];
  const excluded: string[] = [];
  let whole = wholeSelection.test(text);
  for (const match of tokens) {
    const key = match[0].toUpperCase();
    if (match[0] !== key && !real.has(key)) continue;
    const lead = before(text, match.index);
    if (notOnly.test(lead)) whole = true;
    else if (exclusion.test(lead)) excluded.push(key);
    if (!named.includes(key)) named.push(key);
  }

  const scope: ParsedQuestion["scope"] = [];
  for (const match of text.matchAll(allProjects)) {
    scope.push({
      phrase: match[0],
      negated: negation.test(before(text, match.index)),
      target: { kind: "all" },
    });
  }
  const seen = new Set<number>();
  for (const pattern of projectPhrases) {
    for (const match of text.matchAll(pattern)) {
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
  for (const match of text.matchAll(projectWork)) {
    const project = match[1];
    if (project && project === project.toUpperCase() && projects.has(project))
      mentioned.add(project);
  }

  return {
    text,
    named,
    excluded,
    focus: whole ? [] : named.filter((key) => !excluded.includes(key)),
    whole,
    scope,
    period: periodOf(text, now),
    projects: [...mentioned],
    sessions: [...new Set([...text.matchAll(sessionToken)].map(([id]) => id.toLowerCase()))],
  };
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

// The question may describe data to read. It cannot choose the population or period that holds it.
export function checkQuestion(
  parsed: ParsedQuestion,
  selection: Selection,
  inSelection: (keys: string[]) => string[],
  projectsInSelection: (projects: string[]) => string[],
  sessionsInSelection: (ids: string[]) => string[] = (ids) => ids
): void {
  const { scope, window } = selection;
  const conflict = (message: string) =>
    new HttpError(409, "scope_conflict", `${message} Change the scope or edit the question.`);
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
  if (parsed.excluded.length)
    throw conflict(`Ask cannot leave ${parsed.excluded.join(", ")} out of the selected scope.`);
  const found = new Set(parsed.named.length ? inSelection(parsed.named) : []);
  const outside = parsed.named.filter((key) => !found.has(key));
  if (outside.length)
    throw conflict(
      `${outside.join(", ")} ${outside.length === 1 ? "is" : "are"} not in the selected scope (${describeScope(scope)}).`
    );
  const held = new Set(parsed.projects.length ? projectsInSelection(parsed.projects) : []);
  const absent = parsed.projects.filter((project) => !held.has(project));
  if (absent.length)
    throw conflict(
      `The selected scope (${describeScope(scope)}) holds no ${absent.join(" or ")} issues.`
    );
  const linked = new Set(parsed.sessions.length ? sessionsInSelection(parsed.sessions) : []);
  const unlinked = parsed.sessions.filter((id) => !linked.has(id));
  if (unlinked.length)
    throw conflict(
      `Session ${unlinked.join(", ")} is not linked to the selected issues during the window.`
    );

  const { period } = parsed;
  if (!period) return;
  if ("vague" in period)
    throw new HttpError(
      409,
      "window_conflict",
      `The question asks for "${period.phrase}", which Ask cannot match to the selected window. Remove the period from the question, or change the window.`
    );
  // A rolling window ends at the snapshot's data cut, which only the read knows, so only a rolling
  // period of the same length can match it.
  const matches =
    "hours" in window
      ? "hours" in period && period.hours === window.hours
      : "hours" in period
        ? Math.abs(Date.parse(window.to) - Date.parse(window.from) - period.hours * hourMs) <=
          toleranceMs
        : Math.abs(Date.parse(window.from) - period.from) <= toleranceMs &&
          Math.abs(Date.parse(window.to) - period.to) <= toleranceMs;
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
