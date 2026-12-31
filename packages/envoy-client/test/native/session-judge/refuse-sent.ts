import type { SessionRefuseRequest } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";

/** @internal A message can have several numbers. The present reading has shown it under the last one, and there a refusal hits it. */
export function refuseFaults(
  { copies, link, store }: Facts,
  { mailbox_id, seq }: Pick<SessionRefuseRequest, "mailbox_id" | "seq">,
  target: string | undefined
): readonly string[] {
  const shown = copies.filter(
    (one) =>
      one.store === mailbox_id &&
      mailbox_id === store &&
      one.link === link &&
      !one.isPast &&
      one.copy.message_id === target
  );
  return shown.length > 0 && shown.every(({ copy }) => copy.seq !== seq || copy.seq < last(shown))
    ? ["8: a refusal goes under another number than the one that shows its message"]
    : [];
}

/** @internal The refusals that hold the place once this message is refused: one answer is enough for a message with several numbers. */
export const refusingAfter = (
  { copies, refusing }: Facts,
  key: string,
  target: string
): Facts["refusing"] =>
  new Map(
    [...refusing].filter(
      ([other, { store, seq }]) =>
        other !== key &&
        !copies.some(
          (one) => one.store === store && one.copy.seq === seq && one.copy.message_id === target
        )
    )
  );

const last = (shown: Facts["copies"]): bigint =>
  shown.reduce((highest, { copy: { seq } }) => (seq > highest ? seq : highest), 0n);
