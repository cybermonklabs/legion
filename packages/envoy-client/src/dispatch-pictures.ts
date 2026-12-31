import {
  PICTURE_SHOWN_MAX_BYTES,
  type PictureType,
  pictureCaption,
  pictureSyntax,
} from "@legion/contracts";
import { UPLOAD_MAX_BYTES } from "./dispatch-file-text";

export const PICTURE_UPLOAD_MAX_BYTES = UPLOAD_MAX_BYTES;

const pictureShownMaxText = `${PICTURE_SHOWN_MAX_BYTES.toLocaleString("en-US")} bytes (5 MB of base64)`;

export function oversizePictureText(name: string, bytes: number): string {
  return `${name} is ${bytes.toLocaleString("en-US")} bytes, over the ${pictureShownMaxText} a model is shown`;
}

export const PICTURES_SHOWN_MAX = 8;

export const PICTURES_SHOWN_MAX_BYTES = 10 * 1024 * 1024;

export { isPictureType, PICTURE_SHOWN_MAX_BYTES, type PictureType } from "@legion/contracts";

export interface ToolImage {
  readonly data: string;
  readonly mimeType: PictureType;
}

export interface LocalPicture {
  readonly path: string;
  readonly name: string;
  readonly file: Blob;
}

export interface AgentArtifactRef {
  readonly session: string;
  readonly slug: string;
  readonly version?: number;
}

export const PICTURE_SNIFF_BYTES = 14;

function bytesAt(bytes: Uint8Array, offset: number, expected: readonly number[]): boolean {
  return expected.every((byte, index) => bytes[offset + index] === byte);
}

export function sniffPictureType(bytes: Uint8Array): PictureType | undefined {
  if (bytesAt(bytes, 0, [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])) return "image/png";
  if (bytesAt(bytes, 0, [0xff, 0xd8, 0xff])) return "image/jpeg";
  if (
    bytesAt(bytes, 0, [0x47, 0x49, 0x46, 0x38]) &&
    (bytes[4] === 0x37 || bytes[4] === 0x39) &&
    bytes[5] === 0x61
  ) {
    return "image/gif";
  }
  if (
    bytesAt(bytes, 0, [0x52, 0x49, 0x46, 0x46]) &&
    bytesAt(bytes, 8, [0x57, 0x45, 0x42, 0x50, 0x56, 0x50])
  ) {
    return "image/webp";
  }
  return undefined;
}

export async function readPictureHead(path: string): Promise<Uint8Array> {
  return new Uint8Array(await Bun.file(path).slice(0, PICTURE_SNIFF_BYTES).arrayBuffer());
}

export function toolImage(bytes: Uint8Array): ToolImage | undefined {
  const mimeType = sniffPictureType(bytes);
  if (mimeType === undefined || bytes.length > PICTURE_SHOWN_MAX_BYTES) return undefined;
  return { data: Buffer.from(bytes).toString("base64"), mimeType };
}

export interface ImageBlock extends ToolImage {
  readonly type: "image";
}

export function imageBlocks(images: readonly ToolImage[]): ImageBlock[] {
  return images.map(({ data, mimeType }) => ({ type: "image", data, mimeType }));
}

export function pictureLine(name: string, address: string): string {
  return `![${pictureCaption(name)}](${address})`;
}

export function withPictureLines(text: string, lines: readonly string[]): string {
  if (lines.length === 0) return text;
  const head = text.trimEnd();
  return head === "" ? lines.join("\n") : `${head}\n\n${lines.join("\n")}`;
}

export function pictureAddresses(text: string): string[] {
  return [...text.matchAll(pictureSyntax())].map((match) => match[1] as string);
}

export interface DatedText {
  readonly text: string;
  readonly at: string;
}

export function picturesNewestFirst(texts: readonly DatedText[]): string[] {
  const ordered = texts
    .map((item, index) => ({ item, index, at: Date.parse(item.at) }))
    .sort(
      (left, right) =>
        (Number.isNaN(right.at) ? 0 : right.at) - (Number.isNaN(left.at) ? 0 : left.at) ||
        left.index - right.index
    );
  return [...new Set(ordered.flatMap(({ item }) => pictureAddresses(item.text)))];
}
