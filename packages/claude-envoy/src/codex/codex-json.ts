import { PICTURE_PLACEHOLDER } from "@legion/contracts"

/** A JSON object of a rollout line. */
export type Json = Record<string, unknown>

export function record(value: unknown): Json | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Json)
    : undefined
}

export function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined
}

export function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined
}

/** The words of a content list Codex writes, each part's text on a line of its own; a string is
 *  its own words. The part at each place of `pictures` is a picture, which reads as the line every
 *  publisher writes in a picture's place for a viewer that reads no list of pictures. */
export function contentText(content: unknown, pictures?: ReadonlySet<number>): string {
  if (typeof content === "string") return content
  if (!Array.isArray(content)) return ""
  const pieces: string[] = []
  for (const [place, part] of content.entries()) {
    const piece = pictures?.has(place) ? PICTURE_PLACEHOLDER : text(record(part)?.["text"])
    if (piece !== undefined) pieces.push(piece)
  }
  return pieces.join("\n")
}
