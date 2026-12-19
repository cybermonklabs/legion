import { record } from "./codex-json"

/** A picture a record holds inline as a data URL: its type, its size in bytes and the place of
 *  its part in the record, where a read of the line finds its bytes again (`lineImage`). */
export interface CodexImage {
  readonly mimeType: string
  readonly bytes: number
  readonly part: number
}

/** A tool call's output as its list of content parts, where Codex wrote one. */
function outputParts(output: unknown): readonly unknown[] | undefined {
  if (Array.isArray(output)) return output
  const asRecord = record(output)
  const parts = asRecord?.["content"] ?? asRecord?.["body"]
  return Array.isArray(parts) ? parts : undefined
}

const DATA_URL = "data:"
const BASE64_MARK = ";base64,"

/** A picture Codex inlines as a data URL of base64 bytes (`data:<type>;base64,<bytes>`): its
 *  type, its bytes as base64, and their size once decoded. */
export function dataImage(
  url: unknown,
): { readonly mimeType: string; readonly data: string; readonly bytes: number } | undefined {
  if (typeof url !== "string" || !url.startsWith(DATA_URL)) return undefined
  const mark = url.indexOf(BASE64_MARK)
  if (mark <= DATA_URL.length) return undefined
  const data = url.slice(mark + BASE64_MARK.length)
  const padding = data.endsWith("==") ? 2 : data.endsWith("=") ? 1 : 0
  return {
    bytes: Math.max(0, Math.floor((data.length * 3) / 4) - padding),
    data,
    mimeType: url.slice(DATA_URL.length, mark),
  }
}

/** The pictures an output's parts hold inline (`input_image`), each by its part's place. */
export function outputImages(output: unknown): CodexImage[] | undefined {
  const images: CodexImage[] = []
  for (const [part, value] of (outputParts(output) ?? []).entries()) {
    const item = record(value)
    const image = item?.["type"] === "input_image" ? dataImage(item["image_url"]) : undefined
    if (image !== undefined) images.push({ bytes: image.bytes, mimeType: image.mimeType, part })
  }
  return images.length === 0 ? undefined : images
}

/** The type and base64 bytes of the picture at `part` of the rollout line `raw`: of a tool
 *  output's parts, or of a completed UserMessage's input (`CodexImage.part`). */
export function lineImage(
  raw: string,
  part: number,
): { readonly mimeType: string; readonly data: string } | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return undefined
  }
  const line = record(parsed)
  const payload = record(line?.["payload"])
  const item = record(payload?.["item"])
  const parts =
    line?.["type"] === "event_msg" && item?.["type"] === "UserMessage"
      ? item["content"]
      : outputParts(payload?.["output"])
  const found = Array.isArray(parts) ? record(parts[part]) : undefined
  const type = found?.["type"]
  const image =
    type === "input_image" || type === "image" ? dataImage(found?.["image_url"]) : undefined
  return image === undefined ? undefined : { data: image.data, mimeType: image.mimeType }
}
