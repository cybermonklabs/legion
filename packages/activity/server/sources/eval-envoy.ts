/**
 * The rules by which `readEvalCell` reads an omp `eval` cell whose text names `envoy_subscribe` or
 * `envoy_unsubscribe`; a cell that names neither is no call. The rules apply in this order, and
 * the first rule that a cell breaks refuses it.
 * `not-python`: the cell's `language` is not `py`.
 * `gate-character`: the cell holds a character other than printable ASCII, LF or tab, so a name
 * that NFKC changes into an Envoy name is refused here.
 * `gate-percent-bang`: the cell holds `%` or `!`, which omp may rewrite before Python runs the cell.
 * `gate-backslash`: the cell holds a backslash.
 * `string`: one lexer pass, left to right, finds a string outside these rules: a `#` in code starts
 * a comment that ends before the next LF; a quote in code starts a string whose prefix, the run of
 * letters, digits and `_` just before it, is in any case "", `r`, `u`, `b`, `br` or `rb` (plain) or
 * `f`, `fr`, `rf`, `t`, `tr` or `rt` (formatted); three equal quotes delimit it, else one; it ends,
 * and a one-quote string ends before LF; in a formatted string, `{{` and `}}` are text, a lone `}`
 * is refused, and a replacement field holds no quote, no `#` and, in a one-quote string, no LF.
 * `brackets`: the brackets of code (the text outside strings and comments) do not balance.
 * `bridge-tool`: an identifier `tool` in code or in a replacement field is not directly followed by
 * `.NAME(`.
 * `bridge-underscore`: an identifier in code or in a replacement field starts with `_`.
 * `bridge-string`: a string holds the word `tool`.
 * `bridge-tool-list`: a `tool.NAME(` calls a tool other than `envoy_subscribe`,
 * `envoy_unsubscribe`, `read`, `grep`, `envoy_list` and `envoy_publish`.
 * `name`: an Envoy name stands other than as the call name of an accepted statement, in a comment,
 * or as the whole `path` value of an accepted read when that value is `xd://envoy_subscribe` or
 * `xd://envoy_unsubscribe`.
 * `order`: a character other than a space, tab, LF or `;` stands before the last accepted
 * statement outside accepted statements and comments, or an assignment is not the last accepted
 * statement.
 * `mixed`: the cell has accepted statements of both calls.
 * An accepted statement starts at the cell's start, after an LF, or after a `;` and its blanks, in
 * code outside brackets, on a line whose first character is not a space or tab, and only spaces or
 * tabs and then `;`, `#`, LF or the end follow it. It is `await tool.envoy_subscribe({'topics':
 * [...]})` with one or more literal topics, or `await tool.envoy_unsubscribe(...)` with literal
 * topics, `{}` or no argument: alone, as `NAME = CALL` with NAME not a keyword, as `print(CALL)`,
 * or as `print((CALL)[KEY])` with a literal string KEY. A literal string here has no prefix.
 * An accepted read is `tool.read({...})` or `tool.read(dict(...))` whose keys are `path` or `i`,
 * each at most once, with literal string values, where `tool` is in code and not after a letter, a
 * digit, `_` or `.`. A subscribe gives the topics of its statements in order; an unsubscribe gives
 * every topic when one of its statements has `{}` or no argument, else the topics in order.
 */
export type Rule =
  | "not-python"
  | "gate-character"
  | "gate-percent-bang"
  | "gate-backslash"
  | "string"
  | "brackets"
  | "bridge-tool"
  | "bridge-underscore"
  | "bridge-string"
  | "bridge-tool-list"
  | "name"
  | "order"
  | "mixed";

/** The reason a refused cell's call is unparsed, by rule; no reason holds `)`. */
export const reasons: { readonly [R in Rule]: string } = {
  "not-python": "eval cell that names an Envoy call and is not Python",
  "gate-character": "eval cell with a character other than printable ASCII, LF or tab",
  "gate-percent-bang": "eval cell with % or !, which omp may rewrite",
  "gate-backslash": "eval cell with a backslash",
  string: "eval cell with a string outside the reader's string rules",
  brackets: "eval cell whose brackets do not balance",
  "bridge-tool": "eval cell that names tool other than as the receiver of a call",
  "bridge-underscore": "eval cell with a name that starts with _",
  "bridge-string": "eval cell with the word tool in a string",
  "bridge-tool-list": "eval cell that calls a tool outside the reader's list",
  name: "eval cell that names an Envoy call outside the reader's statements",
  order: "eval cell with code before its last Envoy call",
  mixed: "eval subscribes and unsubscribes",
};

/** Whether the text holds `envoy_subscribe` or `envoy_unsubscribe` anywhere. */
export function envoyName(s: string): boolean {
  return /envoy_(?:un)?subscribe/.test(s);
}

/** A string, formatted string or comment of a cell, as offsets; a string's span holds its prefix. */
export type Span = { kind: "string" | "fstring" | "comment"; start: number; end: number };

/** What `readEvalCell` gives: no call, a refusal by one rule, or the call with its topics. */
export type EvalAnswer =
  | null
  | { refused: Rule }
  | { op: "subscribe" | "unsubscribe"; topics: string[] | null };

const words = (text: string): Record<string, true> =>
  Object.fromEntries(text.split(" ").map((w) => [w, true]));
const plainPrefixes: Record<string, true> = { "": true, ...words("r u b br rb") };
const formattedPrefixes = words("f fr rf t tr rt");
const listedTools = words("envoy_subscribe envoy_unsubscribe read grep envoy_list envoy_publish");
const addresses = words("xd://envoy_subscribe xd://envoy_unsubscribe");
const keywords = words(
  "False None True and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield"
);

const ws = "[ \\t]*";
const str = `(?:'[^'\\n]*'|"[^"\\n]*")`;
const list = `${str}(?:${ws},${ws}${str})*(?:${ws},)?`;
const topics = (group: string, items = list) =>
  `\\{${ws}(?:'topics'|"topics")${ws}:${ws}\\[${ws}(?<${group}>${items})${ws}\\]${ws}(?:,${ws})?\\}`;
const call =
  `await[ \\t]+tool\\.(?:(?<sub>envoy_subscribe)\\(${ws}${topics("subTopics")}${ws}\\)` +
  `|(?<unsub>envoy_unsubscribe)\\(${ws}(?:${topics("unsubTopics", `(?:${list})?`)}|\\{${ws}\\})?${ws}\\))`;
const templates = [
  ["S1", new RegExp(call, "dy")],
  ["S2", new RegExp(`(?<target>[A-Za-z_][A-Za-z0-9_]*)${ws}=${ws}${call}`, "dy")],
  ["S3", new RegExp(`print\\(${ws}${call}${ws}\\)`, "dy")],
  [
    "S4",
    new RegExp(`print\\(${ws}\\(${ws}${call}${ws}\\)${ws}\\[${ws}${str}${ws}\\]${ws}\\)`, "dy"),
  ],
] as const;
const statementEnd = /[ \t]*(?:;|#|\n|$)/y;
const readOpen = new RegExp(`tool\\.read\\(${ws}(?:(\\{)|dict\\()${ws}`, "y");
const dictKey = new RegExp(`(?:'(i|path)'|"(i|path)")${ws}:${ws}`, "y");
const keywordKey = new RegExp(`(i|path)${ws}=${ws}`, "y");
const literal = new RegExp(str, "y");
const separator = new RegExp(`${ws},${ws}`, "y");
const dictClose = new RegExp(`${ws}(?:,${ws})?\\}${ws}\\)`, "y");
const keywordClose = new RegExp(`${ws}(?:,${ws})?\\)${ws}\\)`, "y");

/**
 * The strings, formatted strings and comments of a cell by the `string` rule of `Rule`, and the
 * spans of the formatted strings' replacement fields, inside their braces; `{ refused: "string" }`
 * when a string breaks that rule.
 */
export function lexPython(
  code: string
): { spans: Span[]; fields: Array<[number, number]> } | { refused: "string" } {
  const spans: Span[] = [];
  const fields: Array<[number, number]> = [];
  const refused = { refused: "string" } as const;
  let i = 0;
  while (i < code.length) {
    const c = code.charAt(i);
    if (c === "#") {
      const lf = code.indexOf("\n", i);
      const end = lf < 0 ? code.length : lf;
      spans.push({ kind: "comment", start: i, end });
      i = end;
      continue;
    }
    if (c !== "'" && c !== '"') {
      i++;
      continue;
    }
    let start = i;
    while (start > 0 && /[A-Za-z0-9_]/.test(code.charAt(start - 1))) start--;
    const prefix = code.slice(start, i).toLowerCase();
    const delimiter = code.startsWith(c.repeat(3), i) ? c.repeat(3) : c;
    let k = i + delimiter.length;
    if (Object.hasOwn(plainPrefixes, prefix)) {
      const end = code.indexOf(delimiter, k);
      if (end < 0 || (delimiter.length === 1 && code.slice(k, end).includes("\n"))) return refused;
      i = end + delimiter.length;
      spans.push({ kind: "string", start, end: i });
      continue;
    }
    if (!Object.hasOwn(formattedPrefixes, prefix)) return refused;
    let depth = 0;
    let field = 0;
    for (;;) {
      if (k >= code.length) return refused;
      const d = code.charAt(k);
      if (d === "\n" && delimiter.length === 1) return refused;
      if (depth === 0) {
        if (code.startsWith(delimiter, k)) break;
        if (code.startsWith("{{", k) || code.startsWith("}}", k)) {
          k += 2;
          continue;
        }
        if (d === "}") return refused;
        if (d === "{") {
          depth = 1;
          field = k + 1;
        }
        k++;
        continue;
      }
      if (d === "'" || d === '"' || d === "#") return refused;
      if (d === "{") depth++;
      else if (d === "}") {
        depth--;
        if (depth === 0) fields.push([field, k]);
      }
      k++;
    }
    i = k + delimiter.length;
    spans.push({ kind: "fstring", start, end: i });
  }
  return { spans, fields };
}

function sticky(re: RegExp, code: string, at: number) {
  re.lastIndex = at;
  return re.exec(code);
}

function readPath(code: string, at: number): { path: [number, number] | null } | null {
  const open = sticky(readOpen, code, at);
  if (open === null) return null;
  const key = open[1] === undefined ? keywordKey : dictKey;
  const close = open[1] === undefined ? keywordClose : dictClose;
  const keys = new Set<string>();
  let path: [number, number] | null = null;
  let pos = readOpen.lastIndex;
  for (;;) {
    const k = sticky(key, code, pos);
    if (k === null) return null;
    const name = k[1] ?? k[2] ?? "";
    const value = sticky(literal, code, key.lastIndex);
    if (value === null || keys.has(name)) return null;
    keys.add(name);
    if (name === "path") path = [value.index, literal.lastIndex];
    pos = literal.lastIndex;
    const between = sticky(separator, code, pos);
    if (between === null || sticky(key, code, separator.lastIndex) === null) break;
    pos = separator.lastIndex;
  }
  return sticky(close, code, pos) === null ? null : { path };
}

type Statement = {
  start: number;
  end: number;
  opAt: number;
  assigned: boolean;
  op: "subscribe" | "unsubscribe";
  topics: string[] | null;
};

function statementAt(code: string, at: number): Statement | undefined {
  for (const [label, template] of templates) {
    const m = sticky(template, code, at);
    if (m === null) continue;
    const target = m.groups?.target;
    if (target !== undefined && Object.hasOwn(keywords, target)) continue;
    if (sticky(statementEnd, code, template.lastIndex) === null) continue;
    const sub = m.groups?.sub !== undefined;
    const opAt = (sub ? m.indices?.groups?.sub : m.indices?.groups?.unsub)?.[0] ?? -1;
    const items = m.groups?.subTopics ?? m.groups?.unsubTopics;
    return {
      start: at,
      end: template.lastIndex,
      opAt,
      assigned: label === "S2",
      op: sub ? "subscribe" : "unsubscribe",
      topics:
        items === undefined
          ? null
          : [...items.matchAll(/'([^'\n]*)'|"([^"\n]*)"/g)].map((t) => t[1] ?? t[2] ?? ""),
    };
  }
  return undefined;
}

/**
 * An `eval` cell's Envoy call by the rules of `Rule`: `null` when the cell makes none, a refusal
 * naming the first rule the cell breaks, or the call's op and topics (`null` topics: every topic).
 */
export function readEvalCell(code: string, language: string | undefined): EvalAnswer {
  if (!envoyName(code)) return null;
  if (language !== "py") return { refused: "not-python" };
  if (/[^\x20-\x7e\n\t]/.test(code)) return { refused: "gate-character" };
  if (/[%!]/.test(code)) return { refused: "gate-percent-bang" };
  if (code.includes("\\")) return { refused: "gate-backslash" };
  const lexed = lexPython(code);
  if ("refused" in lexed) return lexed;
  const { spans, fields } = lexed;
  const inSpan = new Array<Span | undefined>(code.length).fill(undefined);
  for (const s of spans) for (let k = s.start; k < s.end; k++) inSpan[k] = s;
  const bare = [...code].map((c, k) => (inSpan[k] === undefined || c === "\n" ? c : " "));
  const depths: number[] = [];
  let depth = 0;
  for (const c of bare) {
    depths.push(depth);
    if ("([{".includes(c)) depth++;
    else if (")]}".includes(c) && --depth < 0) return { refused: "brackets" };
  }
  if (depth !== 0) return { refused: "brackets" };
  const cfChars = [...bare];
  for (const [from, to] of fields) for (let k = from; k < to; k++) cfChars[k] = code.charAt(k);
  const cf = cfChars.join("");
  const identifiers = [...cf.matchAll(/[A-Za-z0-9_]+/g)];
  const toolAt = (w: RegExpExecArray) =>
    !/^\.[A-Za-z_][A-Za-z0-9_]*\(/.test(cf.slice(w.index + w[0].length));
  if (identifiers.some((w) => w[0] === "tool" && toolAt(w))) return { refused: "bridge-tool" };
  if (identifiers.some((w) => w[0].startsWith("_"))) return { refused: "bridge-underscore" };
  const word = /(?<![A-Za-z0-9_])tool(?![A-Za-z0-9_])/;
  if (spans.some((s) => s.kind !== "comment" && word.test(code.slice(s.start, s.end))))
    return { refused: "bridge-string" };
  for (const m of cf.matchAll(/(?<![A-Za-z0-9_])tool\.([A-Za-z_][A-Za-z0-9_]*)\(/g))
    if (!Object.hasOwn(listedTools, m[1] ?? "")) return { refused: "bridge-tool-list" };

  const lineStarts = [0];
  const starts = new Set([0]);
  for (let k = 0; k < code.length; k++) {
    if (code.charAt(k) === "\n" && inSpan[k] === undefined && depths[k] === 0) {
      lineStarts.push(k + 1);
      starts.add(k + 1);
    }
    if (bare[k] === ";" && depths[k] === 0) {
      let s = k + 1;
      while (code.charAt(s) === " " || code.charAt(s) === "\t") s++;
      starts.add(s);
    }
  }
  const accepted: Statement[] = [];
  for (const s of [...starts].sort((a, b) => a - b)) {
    const line = lineStarts.filter((a) => a <= s).at(-1) ?? 0;
    if (code.charAt(line) === " " || code.charAt(line) === "\t") continue;
    const statement = statementAt(code, s);
    if (statement !== undefined) accepted.push(statement);
  }

  const readPaths = new Set<string>();
  for (let p = code.indexOf("tool.read("); p >= 0; p = code.indexOf("tool.read(", p + 1)) {
    if (bare[p] !== "t" || /[A-Za-z0-9_.]/.test(code.charAt(p - 1))) continue;
    const read = readPath(code, p);
    if (read?.path) readPaths.add(read.path.join(":"));
  }
  const opAt = new Set(accepted.map((a) => a.opAt));
  for (const m of code.matchAll(/envoy_(?:un)?subscribe/g)) {
    const span = inSpan[m.index];
    if (opAt.has(m.index) || span?.kind === "comment") continue;
    if (
      span?.kind === "string" &&
      readPaths.has(`${span.start}:${span.end}`) &&
      Object.hasOwn(addresses, code.slice(span.start + 1, span.end - 1))
    )
      continue;
    return { refused: "name" };
  }

  const last = accepted.at(-1);
  if (last === undefined) return null;
  const allowed = new Array<boolean>(code.length).fill(false);
  for (const a of accepted) for (let k = a.start; k < a.end; k++) allowed[k] = true;
  for (const s of spans)
    if (s.kind === "comment") for (let k = s.start; k < s.end; k++) allowed[k] = true;
  for (let k = 0; k < last.start; k++)
    if (!allowed[k] && !" \t\n;".includes(code.charAt(k))) return { refused: "order" };
  if (accepted.slice(0, -1).some((a) => a.assigned)) return { refused: "order" };
  if (accepted.some((a) => a.op !== last.op)) return { refused: "mixed" };
  if (accepted.some((a) => a.topics === null)) return { op: last.op, topics: null };
  return { op: last.op, topics: accepted.flatMap((a) => a.topics ?? []) };
}
