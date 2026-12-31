import type { SessionRefuseRequest } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import { callKey } from "./types";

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

/** @internal The refusals that hold the place once one is answered, which is enough for a message with several numbers. Another one of
 * that message still counts while it is out. */
export function refusingAfter(
  { copies, open, refusing }: Facts,
  key: string,
  target: string
): Facts["refusing"] {
  const out = new Set([...open.values()].map(({ request }) => callKey(request)));
  const isOver = ([other, { store, seq }]: readonly [string, { store: string; seq: bigint }]) =>
    other === key ||
    (!out.has(other) &&
      copies.some(
        (one) => one.store === store && one.copy.seq === seq && one.copy.message_id === target
      ));
  return new Map([...refusing].filter((entry) => !isOver(entry)));
}

const last = (shown: Facts["copies"]): bigint =>
  shown.reduce((highest, { copy: { seq } }) => (seq > highest ? seq : highest), 0n);
