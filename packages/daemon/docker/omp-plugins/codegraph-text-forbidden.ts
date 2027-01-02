// One sentence: up to the first ., ! or ? that ends it, with any closing quote or bracket after it, so a dot in a path
// does not end it.
const SENTENCE = String.raw`(?:(?![.!?]["'\`)\]]*(?:\s|$))[^\n])*?`;
// Not a report of what a process did or could not do ("PID 42 has already run ...", "could not remove ...").
const REPORTS = "has|have|had|could not|couldn't|cannot|can't|did not|didn't|failed to|unable to";
const INSTRUCTION = String.raw`(?<!\b(?:${REPORTS})\s+(?:\w+\s+)?)`;
// The words as words, not a part of a path, a file name or a longer word ("/p/fix-init-race", "/w/remove-lock").
const WORD = (words: string) => String.raw`(?<![\w/.-])(?:${words})(?![\w/-]|\.\w)`;

const FORBIDDEN_PATTERNS = [
  {
    id: 1,
    name: "CLI maintenance command",
    pattern: /codegraph["'`\s]+(init|index|sync|unlock)\b/g,
  },
  {
    id: 2,
    name: "tool maintenance example",
    pattern: /action:\s*["'`](init|index|sync|unlock)["'`]/g,
  },
  {
    id: 3,
    name: "re-index, re-run, re-sync, run indexing, or run init()",
    pattern:
      /\bre-?(index(?:ed|es|ing)?|run(?:ning|s)?|ran|sync(?:ed|s|ing)?)\b|\brun\s+(?:init\(\)|indexing\b)/gi,
  },
  {
    id: 4,
    name: "index maintenance advice",
    pattern:
      /\b(rebuild|re-build|refresh|repair|maintain)\w*\b[^.\n]*\bindex\b|\bindex\b[^.\n]*\b(rebuild|refresh|repair)\w*\b/gi,
  },
  {
    id: 5,
    name: "initial imperative about the index",
    pattern:
      /(^|[.!?:;]\s+|^\W+)(build|rebuild|refresh|repair|update|sync|initiali[sz]e|init|unlock)\b[^.\n]*\b(index|graph|codegraph)\b/gi,
  },
  {
    id: 6,
    name: "run, use or call a maintenance action, in any case",
    pattern: /\b(?:run|use|call|try)\b[^.\n]*\b(?:init|index|sync|unlock)["'`]?\s+action\b/gi,
  },
  {
    id: 7,
    name: "retry",
    pattern: /\bre-?try\b(?!\()/gi,
  },
  {
    id: 8,
    name: "init instruction",
    pattern: new RegExp(
      `${INSTRUCTION}${WORD("run|use|call|invoke|execute")}${SENTENCE}${WORD("init(?:iali[sz]e)?")}`,
      "gi"
    ),
  },
  {
    id: 9,
    name: "stale-lock repair advice",
    pattern: new RegExp(
      String.raw`${INSTRUCTION}${WORD("rm|remove|delete|unlink")}${SENTENCE}(?:\block\b|\.pid\b)|${INSTRUCTION}${WORD("run|use|call|try")}${SENTENCE}${WORD("unlock")}`,
      "gi"
    ),
  },
] as const;

const PATTERNS = FORBIDDEN_PATTERNS.map((entry) => ({
  ...entry,
  first: new RegExp(entry.pattern.source, entry.pattern.flags.replace(/[gy]/g, "")),
}));

export function findForbiddenMatches(text: string) {
  const matches: { id: number; name: string; lineNumber: number; line: string; match: string }[] =
    [];
  const lines = text.split(/\r?\n/);
  for (const [index, line] of lines.entries()) {
    for (const { id, name, pattern, first } of PATTERNS) {
      if (!first.test(line)) continue;
      for (const [match] of line.matchAll(pattern))
        matches.push({ id, name, lineNumber: index + 1, line, match });
    }
  }
  return matches;
}

export const LEGION_CODEGRAPH_RULE =
  "In a Legion issue pod only the launcher's warm-up builds and updates this CodeGraph index; a session never does. Before a local query or a `status` call, run `find <project>/.codegraph/legion-warm.lock -mmin -1 2>/dev/null`: while it prints the path, the warm-up is building, so read the source and make no local `codegraph` call. A call with a nonempty `repo` or `ref` asks the hosted CodeGraph service, not this index, so the warm-up does not stop it. Read a file changed since the build, and any project with no index, from the source with your usual tools.";

export const CHANGED_FILE =
  "Read it from the source: only the launcher's warm-up updates the index.";
export const CHANGED_FILES =
  "Read them from the source: only the launcher's warm-up updates the index.";
export const CHANGED_STATUS =
  "Read the changed files from the source: only the launcher's warm-up updates the index.";
export const NO_INDEX =
  "No CodeGraph index here: read the source with your usual tools; only the launcher's warm-up builds the index.";
export const EMPTY_INDEX =
  "The index holds no file yet: read the source with your usual tools; only the launcher's warm-up fills the index.";
export const BUILD_RUNNING =
  "An index build is running in another process: read the source, and make no local `codegraph` call until it ends.";
export const INCOMPLETE_INDEX = "Read the source for what it lacks.";
export const EXCLUDED_REPOS =
  "Read those excluded files from the source: only the launcher's warm-up builds the index.";
export const FROZEN_INDEX =
  "The CodeGraph index does not pick up edits on its own. Read a file changed since the build from the source: only the launcher's warm-up updates the index.";
export const OVERSIZED_WAL =
  "The write-ahead log is larger than the database — killed sessions left it behind; if it persists after a reclamation attempt, another live CodeGraph process is holding it.";
export const MAINTENANCE_ONLY =
  "Only the launcher's warm-up builds and updates the index. Read the source with your usual tools.";
