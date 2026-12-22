// This policy check uses JavaScript regexes on coarse surface spans, not the Go translator.
export function configuredRefusal(pattern: string, flags: string, compiles: boolean): string {
  if (!compiles) return "invalid-javascript";
  if (/[iuv]/.test(flags)) return "unicode-or-case-folding";
  if (Buffer.byteLength(pattern, "utf8") > 64 * 1024) return "size-limit";

  const spans = pattern.match(/\\[\s\S]|\[(?:\\[\s\S]|[^\\\]])*\]|[\s\S]/g) ?? [];
  let syntax = "";
  let decimalEscape = false;
  for (const span of spans) {
    if (span.startsWith("\\")) {
      if (span === "\\k") return "named-capture";
      decimalEscape ||= /^\\[1-9]$/.test(span);
      syntax += "\0";
    } else if (span.startsWith("[") && span.endsWith("]")) {
      const content = span.slice(1, -1).replace(/^\^/, "");
      const items = content.match(/\\[\s\S]|[\s\S]/g) ?? [];
      if (items.includes("\\k")) return "named-capture";
      const classEscape = /^\\[dDsSwW]$/;
      if (
        items
          .slice(1, -1)
          .some(
            (item, i) =>
              item === "-" &&
              (classEscape.test(items[i] ?? "") || classEscape.test(items[i + 2] ?? ""))
          )
      ) {
        return "class-escape-dash";
      }
      syntax += "\0";
    } else {
      syntax += span;
    }
  }
  let depth = 0;
  for (const char of syntax) {
    if (char === "(") depth++;
    if (char === ")") depth--;
    if (depth > 1000) return "size-limit";
  }
  if (/\(\?<[^=!]/.test(syntax)) return "named-capture";
  if (/\(\?[ims-]+:/.test(syntax)) return "inline-flags";
  if (decimalEscape && /\((?!\?)/.test(syntax)) return "decimal-escape-with-capture";
  if (/\)(?:[*+]|\{\d+,\d*\})\?/.test(syntax)) return "lazy-group-repetition";
  for (const [, min, max] of syntax.matchAll(/\{(\d+)(?:,(\d*))?\}/g)) {
    if (Number(min) > 65535 || Number(max) > 65535) return "size-limit";
  }
  return "";
}
