import { heldSecretFragment } from "@legion/contracts/held-secrets";
import { textHead } from "./ask-answer";

const REDACTED = "[redacted]";

export const EXCERPT_SCAN_LIMIT = 64 * 1024;

const BEARER_PIECE = 8;

export type Tokens = string | readonly string[];

export function redactSentTokens(text: string, tokens: Tokens): string {
  const presented = (typeof tokens === "string" ? [tokens] : tokens).map((token) => token.trim());
  const fragments = presented.map(heldSecretFragment);
  const lengths = fragments.map((part) => Math.min(BEARER_PIECE, part.length));
  const longest = Math.max(0, ...lengths);
  if (longest === 0) return text.slice(0, EXCERPT_SCAN_LIMIT);
  const scanned = text.slice(0, EXCERPT_SCAN_LIMIT + longest - 1);
  const covered = new Uint8Array(scanned.length);
  fragments.forEach((fragment, index) => {
    const full = presented[index];
    if (full !== undefined && full !== fragment) {
      for (
        let at = text.indexOf(full);
        at !== -1 && at < EXCERPT_SCAN_LIMIT;
        at = text.indexOf(full, at + 1)
      ) {
        covered.fill(1, at, at + full.length);
      }
    }
    const length = lengths[index] ?? 0;
    if (length === 0) return;
    const pieces = new Set<string>();
    for (let at = 0; at + length <= fragment.length; at++) {
      pieces.add(fragment.slice(at, at + length));
    }
    for (const piece of pieces) {
      let found = scanned.indexOf(piece);
      while (found !== -1 && found < EXCERPT_SCAN_LIMIT) {
        covered.fill(1, found, found + length);
        found = scanned.indexOf(piece, found + 1);
      }
    }
  });
  let redacted = "";
  let kept = 0;
  for (let start = covered.indexOf(1); start !== -1; start = covered.indexOf(1, kept)) {
    redacted += `${scanned.slice(kept, start)}${REDACTED}`;
    const end = covered.indexOf(0, start);
    kept = end === -1 ? scanned.length : end;
  }
  return `${redacted}${scanned.slice(kept, EXCERPT_SCAN_LIMIT)}`.slice(0, EXCERPT_SCAN_LIMIT);
}

function redactServerUrls(text: string): string {
  return text.replace(
    /(?<![\w+.-])[a-z][a-z0-9+.-]*:\/\/[^\s"`<>]+|(?<![\w/:])\/\/[^\s"`<>]+|(?<![\w/@.-])((?:[^\s"`<>/@]+@)?(?:[a-z0-9-]+\.)+[a-z]{2,63}(?::[0-9]{1,5})?\/[^\s"`<>]*[?#][^\s"`<>]+)|(?<![\w/@.:+-])((?:[a-z0-9_.~%+-][^\s"`<>?#/@:]*)?\/[^\s"`<>?#]*[?#][^\s"`<>]+)/gi,
    (found: string, bareHost: string | undefined, relative: string | undefined, at: number) => {
      // Keep a closing quote only when the source opened one.
      const quotedEnd = text[at - 1] === "'" ? /'[),.;]*$/.exec(found) : null;
      const quoted = quotedEnd === null ? found : found.slice(0, quotedEnd.index);
      const base = "https://dispatch.invalid";
      const scheme = bareHost === undefined ? "" : "https://";
      // Trailing punctuation inside a query value or a private fragment may be
      // part of that value, so it is masked with it. After a host, port or path
      // it ends the sentence, so it stays outside the address.
      const whole = URL.parse(scheme + quoted, base);
      const masksTail = whole !== null && (whole.search !== "" || whole.hash.includes("="));
      const address = masksTail ? quoted : quoted.replace(/[),.;']+$/, "");
      const closing = found.slice(address.length);
      const url = masksTail ? whole : URL.parse(scheme + address, base);
      if (url === null) return REDACTED;
      const privateFragment = url.hash.includes("=");
      if (!url.username && !url.password && !url.search && !privateFragment) return found;
      if (relative !== undefined && (url.origin !== base || url.username || url.password)) {
        return REDACTED;
      }
      url.username = "";
      url.password = "";
      if (url.search !== "") {
        url.search = url.search
          .slice(1)
          .split("&")
          .map((field) => {
            const equal = field.indexOf("=");
            const name = field.slice(0, equal);
            return equal > 0 && /^[a-z][a-z0-9_.-]{0,63}$/i.test(name)
              ? `${name}=${REDACTED}`
              : REDACTED;
          })
          .join("&");
      }
      if (privateFragment) url.hash = REDACTED;
      if (relative !== undefined) {
        return `${address.split(/[?#]/, 1)[0]}${url.search}${url.hash}${closing}`;
      }
      const safe = address.startsWith("//")
        ? url.href.slice(url.protocol.length)
        : bareHost === undefined
          ? url.href
          : url.href.slice("https://".length);
      return safe + closing;
    }
  );
}

function scrubDiagnostic(text: string, tokens: Tokens, plainText: boolean): string {
  const redacted = redactSentTokens(redactServerUrls(text), tokens);
  const readable = plainText
    ? redacted
        .replace(/<(script|style)\b[^<>]*>(?:[\s\S]*?<\/\1\s*>|[\s\S]*$)/gi, " ")
        .replace(/<[^<>]*>/g, " ")
    : redacted;
  return readable
    .replace(
      /(\b(?:authorization|dpop)["']?\s*[:=]\s*(?:\[(?!redacted\])\s*)?["']?(?:(?:bearer|basic|digest|token|dpop)\s+)?)(?:\[redacted\]|[^\s"'<>,;\]]+)/gi,
      `$1${REDACTED}`
    )
    .replace(/(\b(?:bearer|dpop)\s+)(?:\[redacted\]|[^\s"'<>,;]+)/gi, `$1${REDACTED}`)
    .replace(/(?<![A-Za-z0-9_-])eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*/g, REDACTED);
}

export function redactServerText(text: string, tokens: Tokens): string {
  return scrubDiagnostic(text, tokens, false);
}

export function excerpt(text: string, tokens: Tokens): string {
  return textHead(scrubDiagnostic(text, tokens, true));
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
