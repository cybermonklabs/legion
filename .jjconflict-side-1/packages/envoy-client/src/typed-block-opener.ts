import {
  type DirectiveAttribute,
  type TypedBlockOpening,
  typedBlockOpening,
} from "@legion/contracts";
import { decodeHTML, replaceCodePoint } from "entities/decode";

export function sameAttributeValue(given: DirectiveAttribute, stored: DirectiveAttribute): boolean {
  return (
    given.text === stored.text ||
    (given.quoted !== undefined &&
      stored.quoted !== undefined &&
      decodeDirectiveAttribute(given.quoted) === decodeDirectiveAttribute(stored.quoted))
  );
}

export interface TypedOpener extends TypedBlockOpening {
  readonly id: string | undefined;
}

export function typedOpenerAt(text: string, at: number): TypedOpener | undefined {
  let end = text.length;
  while (end > at && (text.charAt(end - 1) === " " || text.charAt(end - 1) === "\t")) end--;
  const opening = typedBlockOpening(text.slice(at, end));
  if (opening === undefined) return undefined;
  const id = opening.attributes.find((attribute) => attribute.name === "id");
  return {
    ...opening,
    id: id?.quoted === undefined ? id?.text.slice(1) : decodeDirectiveAttribute(id.quoted),
  };
}

function decodeDirectiveAttribute(raw: string): string {
  let amp = raw.indexOf("&");
  if (amp === -1) return raw;
  let decoded = "";
  let at = 0;
  for (; amp !== -1; amp = raw.indexOf("&", at)) {
    decoded += raw.slice(at, amp);
    let i = 1;
    if (raw.charAt(amp + 1) === "#") {
      const hex = raw.charAt(amp + 2) === "x" || raw.charAt(amp + 2) === "X";
      let x = 0;
      i = hex ? 3 : 2;
      while (raw.length - amp > 3 && amp + i < raw.length) {
        const c = raw.charAt(amp + i++);
        const digit = (hex ? /^[0-9A-Fa-f]$/ : /^[0-9]$/).test(c) ? Number.parseInt(c, 16) : -1;
        if (digit >= 0) {
          x = (Math.imul(x, hex ? 16 : 10) + digit) | 0;
          continue;
        }
        if (c !== ";") i--;
        break;
      }
      if (raw.length - amp <= 3 || i <= 3) {
        decoded += "&";
        i = 1;
      } else {
        decoded += String.fromCodePoint(x < 0 ? 0xfffd : replaceCodePoint(x));
      }
    } else {
      while (/^[A-Za-z0-9]$/.test(raw.charAt(amp + i))) i++;
      if (raw.charAt(amp + i) === ";") i++;
      const reference = raw.slice(amp, amp + i);
      decoded += reference === "&nLt;" || reference === "&nGt;" ? reference : decodeHTML(reference);
    }
    at = amp + i;
  }
  return decoded + raw.slice(at);
}
