import type { SessionRequest } from "../../../src/native/session";
import type { World } from "./world";

export const KINDS = [
  "a read",
  "a receipt",
  "a list at a start",
  "a whole list",
  "a list with changes",
  "a list for new rights",
  "a save",
  "an ask for the whole list",
  "a host call",
] as const;
export type Kind = (typeof KINDS)[number];

/** @internal Which of the kinds a call to the service is. The first list under new rights looks like one without a change, so
 * whether a list is stored under the present rights has to be known when it goes out. */
export function kindOf({ verb, request }: SessionRequest, isListed: boolean): Kind | undefined {
  if (verb === "mail") return "a read";
  if (verb === "receipt") return "a receipt";
  if (verb === "refuse" || "end" in request) return undefined;
  if (request.whole) return "a whole list";
  if (request.start) return "a list at a start";
  return isListed ? "a list with changes" : "a list for new rights";
}

/** @internal What has no answer yet: on the present connection, and at the host. */
export function openIn({ ways, link, host, late }: World): ReadonlySet<Kind> {
  const open = new Set<Kind>();
  for (const way of ways) {
    if (way.kind !== "live" && way.verb !== "heartbeat" && way.link.name === link?.name) {
      if (way.opens !== undefined) open.add(way.opens);
    }
  }
  if (host.open.length > 0) open.add("a host call");
  if (late.save !== undefined) open.add("a save");
  if (late.isAsked) open.add("an ask for the whole list");
  return open;
}

/** @internal Each two of the kinds once. */
export function pairsOf(kinds: ReadonlySet<Kind>): readonly string[] {
  const present = KINDS.filter((kind) => kinds.has(kind));
  return present.flatMap((one, at) => present.slice(at + 1).map((other) => `${one} + ${other}`));
}
