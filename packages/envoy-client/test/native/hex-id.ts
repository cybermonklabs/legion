import type { SessionGapId } from "@legion/contracts/envoy-native";

/** A fixed id of 32 lowercase hexadecimal digits for these words, as the service makes one for a gap or a list. */
export const hexId = (...words: readonly (string | number | bigint)[]): string =>
  Buffer.from(words.join("/")).toString("hex").slice(-32).padStart(32, "0");

export const gapIdOf = ({ session, gap_id }: SessionGapId): SessionGapId => ({ session, gap_id });
