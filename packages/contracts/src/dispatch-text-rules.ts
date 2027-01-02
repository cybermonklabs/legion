export const SESSION_ID_PATTERN = "[^/?#\\s\\p{Z}\\p{Cc}<>\"'`\\[\\]|]+";

const sessionIdOnly = new RegExp(`^${SESSION_ID_PATTERN}$`, "u");

export function isSessionId(value: string): boolean {
  return sessionIdOnly.test(value);
}

const idPrefixPattern = /^[0-9a-f][0-9a-f-]{7,}$/i;
const wholeIdPattern =
  /^(?:[0-9a-f]{32}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i;

export function isIdPrefix(value: string): boolean {
  return idPrefixPattern.test(value) && !wholeIdPattern.test(value);
}

export function utf8Bytes(value: string): number {
  let bytes = 0;
  for (const character of value) {
    const code = character.codePointAt(0) ?? 0;
    bytes += code < 0x80 ? 1 : code < 0x800 ? 2 : code < 0x10000 ? 3 : 4;
  }
  return bytes;
}

export function utf8UnitBytes(unit: number): number {
  if (unit < 0x80) return 1;
  return unit < 0x800 || (unit >= 0xd800 && unit < 0xe000) ? 2 : 3;
}

export const MAX_REFERENCE_TARGET_BYTES = 2048;

export function referenceTargetFits(target: string): boolean {
  return utf8Bytes(target) <= MAX_REFERENCE_TARGET_BYTES;
}

export function pictureCaption(name: string): string {
  return name.replace(/[\\[\]`]/g, "\\$&").replace(/\s+/g, " ");
}

export const PENDING_PICTURE_PREFIX = "pending-upload:";

const pendingPicturePattern = new RegExp(
  `^${PENDING_PICTURE_PREFIX}[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`
);

export function pendingPictureAddress(id: string): string {
  return `${PENDING_PICTURE_PREFIX}${id}`;
}

export function isPendingPictureAddress(src: string): boolean {
  return pendingPicturePattern.test(src);
}

const PICTURE_CAPTION = String.raw`(?:\\.|[^\\\]\n]){0,512}`;
const PICTURE_ADDRESS = String.raw`dispatch://[^\s()]{1,2048}@v[1-9][0-9]{0,18}`;
const PICTURE_TITLE = String.raw`(?:\s{1,4}"(?:\\.|[^\\"]){0,256}")?`;
const PICTURE_SYNTAX = String.raw`!\[${PICTURE_CAPTION}\]\((${PICTURE_ADDRESS})${PICTURE_TITLE}\)`;

export function pictureSyntax(): RegExp {
  return new RegExp(PICTURE_SYNTAX, "g");
}

export function blockPlaceholder(type: string): string {
  return `[${type}]`;
}

export const PICTURE_PLACEHOLDER = blockPlaceholder("image");

export const PICTURE_SHOWN_MAX_BYTES = 3_750_000;

export function trimmedLines(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
}

export function comparableLines(text: string): string[] {
  return trimmedLines(text.replace(pictureSyntax(), ""));
}

export type PictureType = "image/png" | "image/jpeg" | "image/gif" | "image/webp";

const PICTURE_TYPES: Readonly<Record<string, true>> = {
  "image/png": true,
  "image/jpeg": true,
  "image/gif": true,
  "image/webp": true,
};

export const PICTURE_ACCEPT = Object.keys(PICTURE_TYPES).join(",");

export function isPictureType(mime: string): mime is PictureType {
  return PICTURE_TYPES[mime] === true;
}
