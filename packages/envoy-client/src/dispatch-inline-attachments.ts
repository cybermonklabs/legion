import { z } from "zod";
import { type ImageBlock, sniffPictureType } from "./dispatch-pictures";

const MAX_RAW_BYTES = 192 * 1024;
const MAX_FRAME_BYTES = 1024 * 1024;
const utf8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
const AttachmentSchema = z
  .array(
    z.union([
      z.strictObject({
        name: z.string().min(1),
        media_type: z.string().min(1),
        size: z.number().int().nonnegative(),
        data: z.string().optional(),
        reason: z.string().min(1).optional(),
      }),
      z.strictObject({ omitted_count: z.number().int().positive() }),
    ])
  )
  .min(1);

export type AttachmentBlock = { readonly type: "text"; readonly text: string } | ImageBlock;

// Keep metadata on one line even when a name contains a control or line separator.
function quote(value: string): string {
  return JSON.stringify(value).replace(
    /[\u007f-\u009f\u2028-\u202e\u2066-\u2069]/g,
    (char) => `\\u${char.charCodeAt(0).toString(16).padStart(4, "0")}`
  );
}

function textFile(mediaType: string, bytes: Uint8Array): string | undefined {
  const type = mediaType.split(";", 1)[0]?.trim().toLowerCase() ?? "";
  if (type === "application/octet-stream") {
    // Browsers use the generic type for unknown extensions, including source files.
    // UTF-8 alone also accepts many binary control bytes, so keep those files opaque.
    for (const byte of bytes) {
      if ((byte < 32 && byte !== 9 && byte !== 10 && byte !== 13) || byte === 127) {
        return undefined;
      }
    }
  } else if (!type.startsWith("text/") && !/(?:[/+])(?:json|xml)$/.test(type)) {
    return undefined;
  }
  try {
    return utf8.decode(bytes);
  } catch {
    return undefined;
  }
}

/** Only the attachment trailer. A malformed extension leaves the original card unchanged. */
export function renderInlineAttachments(wire: unknown): AttachmentBlock[] | undefined {
  if (typeof wire !== "string" || wire.length > MAX_FRAME_BYTES) return undefined;
  let decoded: unknown;
  try {
    decoded = JSON.parse(wire);
  } catch {
    return undefined;
  }
  const parsed = AttachmentSchema.safeParse(decoded);
  if (!parsed.success) return undefined;
  let remaining = MAX_RAW_BYTES;
  const blocks: AttachmentBlock[] = [];
  for (const [index, file] of parsed.data.entries()) {
    if ("omitted_count" in file) {
      if (index !== parsed.data.length - 1) return undefined;
      const count = file.omitted_count;
      blocks.push({
        type: "text",
        text: `${count} more omitted ${count === 1 ? "file" : "files"} could not be listed in this delivery.`,
      });
      continue;
    }
    const { name, media_type, size, data, reason } = file;
    const label = `Dispatch attachment ${quote(name)} (${quote(media_type)}, ${size} bytes)`;
    if (data === undefined) {
      if (reason === undefined) return undefined;
      blocks.push({ type: "text", text: `${label} — omitted: ${quote(reason)}` });
      continue;
    }
    if (reason !== undefined || size > remaining || data.length !== 4 * Math.ceil(size / 3)) {
      return undefined;
    }
    const bytes = Buffer.from(data, "base64");
    if (bytes.length !== size || bytes.toString("base64") !== data) return undefined;
    remaining -= size;
    const mimeType = sniffPictureType(bytes);
    if (mimeType !== undefined) {
      blocks.push({ type: "text", text: label }, { type: "image", data, mimeType });
      continue;
    }
    const text = textFile(media_type, bytes);
    blocks.push({
      type: "text",
      text: text === undefined ? `${label} — base64:\n${data}` : `${label} — UTF-8 text:\n${text}`,
    });
  }
  return blocks;
}
