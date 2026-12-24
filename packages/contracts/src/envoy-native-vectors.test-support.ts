import { textBytes } from "./envoy-native-text";

export interface VectorSplice {
  readonly at: string;
  readonly bytes: readonly number[];
}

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

export function refusalOf(decode: () => unknown): string | undefined {
  try {
    decode();
  } catch (error) {
    return (error as Error).message;
  }
  return undefined;
}
