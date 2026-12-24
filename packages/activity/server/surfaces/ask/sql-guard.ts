import { HttpError } from "../../http";

const maxLength = 20_000;
const firstKeywords = new Set(["SELECT", "WITH", "VALUES"]);
const writeKeywords = new Set([
  "ATTACH",
  "DETACH",
  "PRAGMA",
  "VACUUM",
  "INSERT",
  "UPDATE",
  "DELETE",
  "CREATE",
  "DROP",
  "ALTER",
  "REINDEX",
  "ANALYZE",
  "BEGIN",
  "COMMIT",
  "ROLLBACK",
  "SAVEPOINT",
  "RELEASE",
  "TRANSACTION",
]);
const refusedFunctions = new Set([
  "load_extension",
  "readfile",
  "writefile",
  "edit",
  "fts3_tokenizer",
]);

type Token = { kind: "word" | "quoted" | "other"; text: string; start: number };

function refuse(message: string): never {
  throw new HttpError(422, "invalid_sql", message);
}

function closing(sql: string, start: number, close: string, doubled: boolean): number {
  let i = start + 1;
  while (i < sql.length) {
    if (sql[i] === close) {
      if (doubled && sql[i + 1] === close) i += 2;
      else return i + 1;
    } else i++;
  }
  const what = close === "'" ? "string" : "quoted name";
  return refuse(`Close the ${what} that starts at character ${start + 1}.`);
}

function tokenize(sql: string): Token[] {
  const tokens: Token[] = [];
  let i = 0;
  while (i < sql.length) {
    const c = sql.charAt(i);
    if (/\s/.test(c)) {
      i++;
    } else if (c === "-" && sql[i + 1] === "-") {
      const end = sql.indexOf("\n", i);
      i = end === -1 ? sql.length : end + 1;
    } else if (c === "/" && sql[i + 1] === "*") {
      // SQLite ends an unclosed block comment at the end of the text.
      const end = sql.indexOf("*/", i + 2);
      i = end === -1 ? sql.length : end + 2;
    } else if (c === "'") {
      const end = closing(sql, i, "'", true);
      tokens.push({ kind: "other", text: sql.slice(i, end), start: i });
      i = end;
    } else if (c === '"' || c === "`" || c === "[") {
      const close = c === "[" ? "]" : c;
      const end = closing(sql, i, close, c !== "[");
      const name = sql.slice(i + 1, end - 1);
      const text = c === "[" ? name : name.replaceAll(`${close}${close}`, close);
      tokens.push({ kind: "quoted", text, start: i });
      i = end;
    } else if (/[A-Za-z_]/.test(c) || c >= "\u0080") {
      // SQLite reads a character from U+0080 up as part of a name, so a keyword next to one is no keyword.
      let end = i + 1;
      while (
        end < sql.length &&
        (/[A-Za-z0-9_$]/.test(sql.charAt(end)) || sql.charAt(end) >= "\u0080")
      ) {
        end++;
      }
      tokens.push({ kind: "word", text: sql.slice(i, end), start: i });
      i = end;
    } else if (/[0-9]/.test(c)) {
      let end = i + 1;
      while (end < sql.length && /[0-9A-Za-z_.]/.test(sql.charAt(end))) end++;
      tokens.push({ kind: "other", text: sql.slice(i, end), start: i });
      i = end;
    } else {
      tokens.push({ kind: "other", text: c, start: i });
      i++;
    }
  }
  return tokens;
}

export function checkExploratorySql(sql: string): string {
  if (sql.length > maxLength) {
    refuse(`The SQL has ${sql.length.toLocaleString("en-US")} characters. Use at most 20,000.`);
  }
  const all = tokenize(sql);
  const end = all.findIndex((token) => token.kind === "other" && token.text === ";");
  if (end !== -1 && end < all.length - 1) {
    refuse("Write one SQL statement. Remove the text after the first semicolon.");
  }
  const tokens = end === -1 ? all : all.slice(0, end);
  const [first] = tokens;
  if (first?.kind !== "word" || !firstKeywords.has(first.text.toUpperCase())) {
    refuse("Write one SQL query that starts with SELECT, WITH or VALUES.");
  }
  for (const [index, token] of tokens.entries()) {
    const next = tokens[index + 1];
    const opens = next?.kind === "other" && next.text === "(";
    const upper = token.text.toUpperCase();
    if (token.kind === "word" && writeKeywords.has(upper)) {
      refuse(
        `Exploratory SQL can only read rows. Remove ${upper}. To use it as a column name, put it in double quotes.`
      );
    }
    if (token.kind === "word" && upper === "REPLACE" && !opens) {
      refuse("Exploratory SQL can only read rows. Use REPLACE only as the replace() function.");
    }
    const name = token.text.toLowerCase();
    if (token.kind !== "other" && refusedFunctions.has(name) && opens) {
      refuse(`Exploratory SQL cannot call ${name}(). Remove it.`);
    }
  }
  return sql.slice(0, end === -1 ? sql.length : all[end]?.start).trimEnd();
}
