import { DISPATCH_BLOCK_UNITS } from "@legion/contracts/dispatch-tools";

export function padTo(head: string, filler: string, length: number): string {
  const padding = filler.repeat(Math.ceil((length - head.length) / filler.length));
  return (head + padding).slice(0, length);
}

export function nestedByIndentation(count: number): string {
  let body = "";
  for (let item = 0; item < count; item += 1) {
    body += `${"  ".repeat(item)}- a\n`;
  }
  return body;
}

export const plainList = "- x\n".repeat(8_000);
export const nestedThenBlankLines = padTo(nestedByIndentation(100), "\n", DISPATCH_BLOCK_UNITS);
export const nestedThenTextLines = padTo(nestedByIndentation(100), "x\n", DISPATCH_BLOCK_UNITS);
export const lazyQuote = `> x\n${"x\n".repeat(15_998)}`;
export const bracketRun = `${"[".repeat(15_000)}${"]".repeat(15_000)}`;
export const calloutBracketRun = `:::callout[${"[".repeat(15_000)}${"]".repeat(14_989)}`;
export const markerChain = `${"- ".repeat(15_999)}x`;
export const directiveOpenersThenLongLine = `${":::a\n".repeat(2_000)}${"x".repeat(21_000)}`;
export const directiveOpenersThenClosers = `${":::a\n".repeat(1_000)}${":::\n".repeat(1_000)}`;

export const heavyBodies: Readonly<Record<string, string>> = {
  "plain-list": plainList,
  "lazy-quote": lazyQuote,
  "bracket-run": bracketRun,
  "callout-bracket-run": calloutBracketRun,
  "marker-chain": markerChain,
  "nested-100-items-then-blank-lines": nestedThenBlankLines,
  "nested-100-items-then-text-lines": nestedThenTextLines,
  "directive-openers-then-long-line": directiveOpenersThenLongLine,
  "directive-openers-then-closers": directiveOpenersThenClosers,
};
