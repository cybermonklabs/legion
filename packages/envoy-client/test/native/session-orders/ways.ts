import type { HeartbeatFence, SessionRequest } from "../../../src/native/session";
import type { Verb } from "../session-mail/types";
import type { Kind } from "./open";
import type { World } from "./world";

export interface Link {
  readonly name: string;
  readonly version: number;
  readonly level: number;
}

/** @internal One frame between the library and the service. The list of them runs beside the timers of the service. */
export type Way =
  | { readonly kind: "live"; readonly link: Link }
  | {
      readonly kind: "request" | "answer";
      readonly link: Link;
      readonly verb: Exclude<Verb, "heartbeat">;
      readonly call: number;
      readonly asked: number;
      readonly request: SessionRequest;
      readonly opens: Kind | undefined;
    }
  | {
      readonly kind: "request" | "answer";
      readonly link: Link;
      readonly verb: "heartbeat";
      readonly call: number;
      readonly asked: number;
      readonly fence: HeartbeatFence;
    };

/** @internal The newest try of a call that has no answer. An older try can have had one: the library took that, or it
 * passed over it and sends the call again after its longest pause, and from outside both look alike until then. */
export interface Unanswered {
  readonly call: number;
  readonly until?: number;
}

export const awaited = ({ verb, request }: SessionRequest): string =>
  verb === "refuse" ? `refuse ${request.seq}` : verb;

/** @internal The calls without an answer once a refusal has one, which is enough for a message with several numbers. */
export function withoutRepeats(
  { copies, unanswered }: Pick<World, "copies" | "unanswered">,
  { mailbox_id, seq }: { readonly mailbox_id: string; readonly seq: bigint }
): World["unanswered"] {
  const own = copies.filter(({ store }) => store === mailbox_id);
  const refused = own.find((one) => one.seq === seq);
  const others = new Set(
    own.flatMap((one) =>
      one.id !== undefined && one.id === refused?.id && one.seq !== seq ? [`refuse ${one.seq}`] : []
    )
  );
  return new Map([...unanswered].filter(([name]) => !others.has(name)));
}

/** @internal Where the frame stands among those on their way: the newest request, or the oldest answer. */
export function wayOf(
  { link, ways }: { readonly link: Link | undefined; readonly ways: readonly Way[] },
  kind: "request" | "answer",
  verb: string,
  isOldest = false
): number {
  const fits = ways.flatMap((way, at) =>
    way.kind === kind && way.verb === verb && (kind === "answer" || way.link.name === link?.name)
      ? [at]
      : []
  );
  return (isOldest || kind === "answer" ? fits[0] : fits.at(-1)) ?? -1;
}
