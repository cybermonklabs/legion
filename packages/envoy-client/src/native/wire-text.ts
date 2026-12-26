/**
 * The text of a message's bytes, read as the Go decoders read the same bytes: strict UTF-8. An
 * invalid byte sequence throws rather than becoming U+FFFD, and a leading byte-order mark is kept
 * as U+FEFF rather than dropped, so the JSON reader or contracts decoder that takes the text next
 * refuses it as it refuses any other malformed body. Every point of the library that turns wire
 * bytes into text before a decoder reads them goes through this one function, and treats its
 * throw as that decoder's refusal.
 */

const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });

/** The UTF-8 text of `bytes`; throws a TypeError for bytes that are no UTF-8. */
export function wireText(bytes: Uint8Array): string {
  return decoder.decode(bytes);
}
