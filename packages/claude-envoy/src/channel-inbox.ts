export function payloadShownAsTextLine(eventId: string, fault: string): string {
  return `envoy-channel: message ${eventId}'s payload is shown as its text; the card could not lay it out (${fault})\n`
}
