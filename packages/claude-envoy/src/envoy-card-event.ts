import { readInboundCard } from "@legion/envoy-client/inbound-card"

/** Keep Dispatch cards whole; show an Envoy sender's words and notes without its envelope. */
export function envoyCardEvent(
  raw: string,
): { readonly origin: string; readonly content: string | undefined } | undefined {
  const card = raw.startsWith("envoy:\n") ? readInboundCard(raw) : undefined
  if (card === undefined) return undefined
  const words = card.words?.text
  return {
    origin: card.from ? `Envoy message from ${card.from}` : "Envoy message",
    content: card.dispatch
      ? raw
      : words === undefined
        ? undefined
        : [
            words,
            ...(card.note === undefined ? [] : [`note: ${card.note}`]),
            ...(card.bodyNote === undefined ? [] : [`body_note: ${card.bodyNote}`]),
          ].join("\n\n"),
  }
}

/** The body a Dispatch message's card carries (`readInboundCard`), which is the stored body of the
 *  message it delivers where the frame carried it whole; undefined for any other card. */
export function dispatchCardWords(raw: string): string | undefined {
  const card = raw.startsWith("envoy:\n") ? readInboundCard(raw) : undefined
  return card?.dispatch === true ? card.words?.text : undefined
}
