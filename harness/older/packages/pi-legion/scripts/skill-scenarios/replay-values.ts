import { createHash } from "node:crypto";

export type Json = Record<string, unknown>;

export function isJson(value: unknown): value is Json {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

export function hex(bytes: string | Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}

export function tokenOf(content: string | Uint8Array): string {
  return `sha256:${hex(content)}`;
}

const GO_SHORT_ESCAPES: Readonly<Partial<Record<string, string>>> = {
  "\u0007": "\\a",
  "\b": "\\b",
  "\f": "\\f",
  "\n": "\\n",
  "\r": "\\r",
  "\t": "\\t",
  "\v": "\\v",
};

export function goQuote(value: string): string {
  let quoted = "";
  for (const each of value) {
    const character = /^\p{Cs}$/u.test(each) ? "\ufffd" : each;
    if (character === '"' || character === "\\") {
      quoted += `\\${character}`;
      continue;
    }
    if (/^[\p{L}\p{M}\p{N}\p{P}\p{S} ]$/u.test(character)) {
      quoted += character;
      continue;
    }
    const point = character.codePointAt(0) ?? 0;
    quoted +=
      GO_SHORT_ESCAPES[character] ??
      (point < 0x20 || point === 0x7f
        ? `\\x${point.toString(16).padStart(2, "0")}`
        : point > 0xffff
          ? `\\U${point.toString(16).padStart(8, "0")}`
          : `\\u${point.toString(16).padStart(4, "0")}`);
  }
  return `"${quoted}"`;
}
