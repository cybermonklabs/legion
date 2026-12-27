import { textBytes } from "./envoy-native-text";

/**
 * The reading of a refused vector of fixtures/envoy-native/ that the record decoders' tests share,
 * as the Go vector tests read it (`spliced` and `refusedFor` in
 * packages/envoy/listenerwire/native/presence_vectors_test.go): its body, and the refusal a test
 * holds to the vector's `reason`, which ends the refusal's message.
 */

/** Raw bytes a vector puts in place of the first `at` of its text: bytes that are not UTF-8,
 *  which a fixture's JSON string cannot hold. */
export interface VectorSplice {
  readonly at: string;
  readonly bytes: readonly number[];
}

/** A vector's body: `text` itself, or its UTF-8 bytes with `splice`'s bytes in place of its first
 *  `splice.at`. */
export function vectorBody(text: string, splice?: VectorSplice): string | Uint8Array {
  if (splice === undefined) return text;
  const at = text.indexOf(splice.at);
  if (at < 0) throw new Error(`the vector's text holds no ${splice.at}`);
  return Uint8Array.from([
    ...textBytes(text.slice(0, at)),
    ...splice.bytes,
    ...textBytes(text.slice(at + splice.at.length)),
  ]);
}

/** The message `decode` refuses with, or undefined where it takes its body. */
export function refusalOf(decode: () => unknown): string | undefined {
  try {
    decode();
  } catch (error) {
    return (error as Error).message;
  }
  return undefined;
}
