import { characterStart, cutText } from "@legion/contracts/text-cut";
import { textHead } from "./ask-answer";

const REDACTED = "[redacted]";

export const EXCERPT_SCAN_LIMIT = 64 * 1024;

const BEARER_PIECE = 8;

export type Tokens = string | readonly string[];

function redactTokens(text: string, tokens: readonly string[]): string {
  const lengths = tokens.map((token) => Math.min(BEARER_PIECE, token.length));
  const longest = Math.max(0, ...lengths);
  if (longest === 0) return cutText(text, EXCERPT_SCAN_LIMIT);
  const scanned = text.slice(0, EXCERPT_SCAN_LIMIT + longest - 1);
  const covered = new Uint8Array(scanned.length);
  tokens.forEach((token, index) => {
    const length = lengths[index] ?? 0;
    if (length === 0) return;
    const pieces = new Set<string>();
    for (let at = 0; at + length <= token.length; at++) pieces.add(token.slice(at, at + length));
    for (const piece of pieces) {
      let found = scanned.indexOf(piece);
      while (found !== -1 && found < EXCERPT_SCAN_LIMIT) {
        covered.fill(1, found, found + length);
        found = scanned.indexOf(piece, found + 1);
      }
    }
  });
  for (let i = 1; i < covered.length; i++) {
    if (covered[i] !== covered[i - 1] && characterStart(scanned, i) < i) {
      covered[i - 1] = 1;
      covered[i] = 1;
    }
  }
  let redacted = "";
  let kept = 0;
  for (let start = covered.indexOf(1); start !== -1; start = covered.indexOf(1, kept)) {
    redacted += `${scanned.slice(kept, start)}${REDACTED}`;
    const end = covered.indexOf(0, start);
    kept = end === -1 ? scanned.length : end;
  }
  return cutText(`${redacted}${scanned.slice(kept, EXCERPT_SCAN_LIMIT)}`, EXCERPT_SCAN_LIMIT);
}

export function excerpt(text: string, tokens: Tokens): string {
  const trimmed = (typeof tokens === "string" ? [tokens] : tokens).map((token) => token.trim());
  const plain = redactTokens(text, trimmed)
    .replace(/<(script|style)\b[^<>]*>(?:[\s\S]*?<\/\1\s*>|[\s\S]*$)/gi, " ")
    .replace(/<[^<>]*>/g, " ");
  return textHead(
    plain
      .replace(
        /(\b(?:authorization|dpop)["']?\s*[:=]\s*(?:\[\s*)?["']?(?:(?:bearer|basic|digest|token|dpop)\s+)?)[^\s"'<>,;\]]+/gi,
        `$1${REDACTED}`
      )
      .replace(/(\b(?:bearer|dpop)\s+)[^\s"'<>,;]+/gi, `$1${REDACTED}`)
      .replace(/(?<![A-Za-z0-9_-])eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*/g, REDACTED)
  );
}

export function bodyForText(text: string, tokens: Tokens, notWhat: string): string {
  const quoted = excerpt(text, tokens);
  if (quoted !== "") return `a body that is not ${notWhat} (${JSON.stringify(quoted)})`;
  if (text === "") return "an empty body";
  const within =
    text.length > EXCERPT_SCAN_LIMIT ? ` in its first ${EXCERPT_SCAN_LIMIT / 1024} KiB` : "";
  const size = Buffer.byteLength(text).toLocaleString("en-US");
  return `a body of ${size} bytes and no readable text${within}`;
}

export function redirectOrigin(
  response: Response,
  url: string,
  tokens: Tokens
): string | undefined {
  if (response.status < 300 || response.status > 399) return undefined;
  const location = response.headers.get("Location");
  if (location === null || location.trim() === "") return undefined;
  let origin: string;
  try {
    origin = new URL(location, url).origin;
  } catch {
    return undefined;
  }
  if (origin === "null") return undefined;
  const shown = excerpt(origin, tokens);
  return shown === "" ? undefined : shown;
}

export class SentTokens {
  readonly #tokens: string[] = [];
  readonly #limit: number | undefined;

  constructor(limit?: number) {
    this.#limit = limit;
  }

  note(presented: Readonly<Record<string, string>> | undefined): void {
    if (presented === undefined) return;
    const header = Object.entries(presented).find(
      ([name]) => name.toLowerCase() === "authorization"
    )?.[1];
    const token =
      header
        ?.trim()
        .replace(/^\S+\s+/, "")
        .trim() ?? "";
    if (token === "" || this.#tokens[0] === token) return;
    const known = this.#tokens.indexOf(token);
    if (known !== -1) this.#tokens.splice(known, 1);
    this.#tokens.unshift(token);
    if (this.#limit !== undefined && this.#tokens.length > this.#limit) {
      this.#tokens.length = this.#limit;
    }
  }

  with(current: string): readonly string[] {
    const held = current.trim();
    if (held === "") return [...this.#tokens];
    return [held, ...this.#tokens.filter((token) => token !== held)];
  }
}
