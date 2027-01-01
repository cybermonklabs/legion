import type {
  SessionMailCopy,
  SessionMailPage,
  SessionReplaced,
} from "@legion/contracts/envoy-native";
import { allOf } from "../../src/native/other-mailboxes";
import type { SessionItem } from "../../src/native/session-state";
import {
  copy,
  currentReceipt,
  known,
  page,
  type Rig,
  type RigOptions,
  STORED,
  session,
  withOptions,
  zero,
} from "./session-bench";

export const A = `${session.slice(0, -4)}000a`;
export const B = `${session.slice(0, -4)}000b`;

/** @internal The name of a session in the ids and the expectations of a test: `own` for the one that runs. */
const nameOf = (id: string): string => (id === session ? "own" : id.slice(-1).toUpperCase());

/** @internal A copy in the mailbox of `of`, whose id is the session's name with its number, as `A3`. */
export const mailOf = (
  of: string,
  seq: number,
  change: Partial<SessionMailCopy> = {}
): SessionMailCopy => copy(seq, { session: of, message_id: `${nameOf(of)}${seq}`, ...change });

export const some = (of: string, from: number, to: number): readonly SessionMailCopy[] =>
  Array.from({ length: to - from + 1 }, (_, at) => mailOf(of, from + at));

const numbers = <T>(of: Readonly<Record<string, number>>, value: (seq: bigint) => T) =>
  new Map(Object.entries(of).map(([id, seq]) => [id, value(BigInt(seq))]));

export const pageOf = (
  through: Readonly<Record<string, number>>,
  copies: readonly SessionMailCopy[] = [],
  rest: Partial<SessionMailPage> = {}
): SessionMailPage =>
  page(copies, 0n, {
    through: numbers(through, (seq) => ({ seq, log_seq: seq * 10n, log_id: "l1" })),
    ...rest,
  });

export const names = (newest: Readonly<Record<string, number>>) => ({
  ...known(),
  newest: numbers(newest, (seq) => seq),
});

/** @internal A session that has signed in with these names, and has their answers. */
export function after(
  replaced: Readonly<Record<string, SessionReplaced>>,
  options: Partial<RigOptions> = {}
): Rig {
  return withOptions({
    changes: [],
    isNew: false,
    replaced: Object.keys(replaced).map((id) => ({ session: id })),
    ...options,
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, replaced: new Map(Object.entries(replaced)) });
}

/** @internal The messages that the host was given, by their ids. */
export const shown = (rig: Rig): readonly string[] =>
  items(rig).map(({ mail: { message_id } }) => message_id);

export const items = (rig: Rig): readonly Extract<SessionItem, { kind: "message" }>[] =>
  rig.given().flatMap(({ item }) => (item.kind === "message" ? [item] : []));

export const handles = (rig: Rig, ...ids: readonly string[]): Rig => {
  for (const id of ids) rig.word(id, "handled");
  return rig;
};

/** @internal The newest receipt is taken. As the service does, the answer names each mailbox that is read. */
export function takesReceipt(rig: Rig): Rig {
  const { mailbox_id, log_id, places } = currentReceipt(rig);
  const named = allOf(rig.state).map(
    ({ session: of, answered }) => [of, places.get(of) ?? answered ?? zero] as const
  );
  return rig.answer("receipt", { mailbox_id, log_id, places: new Map(named) });
}

/** @internal The host handles each message that it was given or gets, and each receipt is taken. */
export function handlesAll(rig: Rig): Rig {
  const open = () =>
    rig.state.row.entries.flatMap(({ item, place }) =>
      "mail" in item && place.kind === "open" ? [item.mail.message_id] : []
    );
  const isOut = () => rig.state.attempts.some(({ kind }) => kind === "receipt");
  while (open().length > 0 || isOut()) {
    handles(rig, ...open());
    if (isOut()) takesReceipt(rig);
  }
  return rig;
}

/** @internal Each read that is out now, or goes for it, has this answer. */
export function reads(rig: Rig, mail: SessionMailPage): Rig {
  for (let n = 0; rig.state.attempts.some(({ kind }) => kind === "mail"); n++) {
    if (n > 5) throw new Error("reads without an end");
    rig.answer("mail", mail);
  }
  return rig;
}

/** @internal The places that the newest receipt names, by session. */
export const placesOf = (rig: Rig): Readonly<Record<string, number>> =>
  Object.fromEntries(
    [...currentReceipt(rig).places].map(([id, { seq }]) => [nameOf(id), Number(seq)])
  );

/** @internal What the newest read names, by session. */
export function afterOf(rig: Rig): Readonly<Record<string, number>> {
  const { request } = rig.last("mail");
  if (request.verb !== "mail") throw new Error("no read");
  return Object.fromEntries(
    [...(request.request.after ?? [])].map(([id, seq]) => [nameOf(id), Number(seq)])
  );
}
