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
] as const;

// Each pattern with a copy that has neither the g nor the y flag: its test reads and writes no
// lastIndex, so a module-level copy holds no state between calls. The global copy each call makes
// keeps every flag of the pattern.
const PATTERNS = FORBIDDEN_PATTERNS.map((entry) => ({
  ...entry,
  first: new RegExp(entry.pattern.source, entry.pattern.flags.replace(/[gy]/g, "")),
}));

// Each line's matches of each pattern, in that order, as line.matchAll(pattern) gives them. Row I
// of codegraph-text.test.ts calls this on every literal of the CodeGraph bundle (about 48,000), and
// matchAll copies the pattern for every line. Here a line is tested first with the stateless copy,
// and only a line that matches gets a global copy of its own, local to this call, to step through
// its matches. An empty match moves on by one code point under the u or v flag and by one code
// unit otherwise, as matchAll does.
export function findForbiddenMatches(text: string) {
  const matches: { id: number; name: string; lineNumber: number; line: string; match: string }[] =
    [];
  const lines = text.split(/\r?\n/);
  for (const [index, line] of lines.entries()) {
    for (const { id, name, pattern, first } of PATTERNS) {
      if (!first.test(line)) continue;
      const each = new RegExp(pattern);
      const codePoints = /[uv]/.test(each.flags);
      for (let found = each.exec(line); found; found = each.exec(line)) {
        matches.push({ id, name, lineNumber: index + 1, line, match: found[0] });
        if (found[0] === "") {
          const at = each.lastIndex;
          each.lastIndex = at + (codePoints && (line.codePointAt(at) ?? 0) > 0xffff ? 2 : 1);
        }
      }
    }
  }
  return matches;
}

export const LEGION_CODEGRAPH_RULE =
  "In a Legion issue pod only the launcher's warm-up builds and updates this CodeGraph index; a session never does. Before a query or a `status` call, run `find <project>/.codegraph/legion-warm.lock -mmin -1 2>/dev/null`: while it prints the path, the warm-up is building, so read the source and make no `codegraph` call. Read a file changed since the build, and any project with no index, from the source with your usual tools.";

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
  "An index build is running in another process: read the source, and make no `codegraph` call until it ends.";
export const INCOMPLETE_INDEX = "Read the source for what it lacks.";
export const EXCLUDED_REPOS =
  "Read those excluded files from the source: only the launcher's warm-up builds the index.";
export const FROZEN_INDEX =
  "The CodeGraph index does not pick up edits on its own. Read a file changed since the build from the source: only the launcher's warm-up updates the index.";
export const OVERSIZED_WAL =
  "The write-ahead log is larger than the database — killed sessions left it behind; if it persists after a reclamation attempt, another live CodeGraph process is holding it.";
export const MAINTENANCE_ONLY =
  "Only the launcher's warm-up builds and updates the index. Read the source with your usual tools.";
