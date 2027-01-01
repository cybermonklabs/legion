const ASKING = new Set([
  "are",
  "can",
  "chart",
  "compare",
  "count",
  "could",
  "describe",
  "did",
  "does",
  "explain",
  "graph",
  "has",
  "how",
  "is",
  "list",
  "plot",
  "should",
  "show",
  "summarize",
  "was",
  "what",
  "what's",
  "when",
  "where",
  "which",
  "who",
  "who's",
  "whose",
  "why",
  "will",
]);

const CHANGING = new Set([
  "add",
  "assign",
  "bump",
  "change",
  "close",
  "create",
  "delete",
  "lower",
  "make",
  "mark",
  "move",
  "raise",
  "remove",
  "rename",
  "reopen",
  "set",
  "split",
  "tag",
  "update",
]);

export interface StandInLine {
  readonly decided: boolean;
  readonly file_second: boolean;
  readonly line: "ask" | "do" | "search";
}

export function standInLine(words: string): StandInLine {
  const said = words
    .trim()
    .toLowerCase()
    .split(/\s+/u)
    .filter((word) => word !== "");
  const first = said[0] ?? "";
  const line =
    words.trim().endsWith("?") || ASKING.has(first) || (first === "tell" && said[1] === "me")
      ? "ask"
      : CHANGING.has(first) && said.length > 1
        ? "do"
        : "search";
  return { decided: true, file_second: false, line };
}
