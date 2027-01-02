import type { HeartbeatMail } from "@legion/contracts/envoy-native";
import { known, type Rig } from "../session-bench";
import { LONG_MS, OTHER_STORE, type Service } from "./service";

type Beat = (service: Service, turn: number) => HeartbeatMail | undefined;
type KnownMail = Extract<HeartbeatMail, { readonly state: "known" }>;

const NEWEST = 3n;

const beat =
  (change: (service: Service, turn: number) => Partial<KnownMail> = () => ({})): Beat =>
  (service, turn) => ({
    ...known(NEWEST),
    log_id: service.list.log_id,
    list_seq: service.list.list_seq,
    ...change(service, turn),
  });

/** @internal What each heartbeat can name, what is right first. */
export const BEATS: Readonly<Record<string, Beat>> = {
  right: beat(),
  "another mailbox": beat(() => ({ mailbox_id: OTHER_STORE })),
  "two mailboxes in turn": beat((_service, turn) => ({
    mailbox_id: turn % 2 === 1 ? OTHER_STORE : "m1",
  })),
  "a new mailbox each time": beat((_service, turn) => ({ mailbox_id: `heartbeat-${turn}` })),
  "a higher number each time": beat((_service, turn) => ({
    newest: known(NEWEST + BigInt(turn)).newest,
  })),
  "the number 0": beat(() => ({ newest: known(0n).newest })),
  "a wait": () => ({ state: "unknown", retry_after_ms: LONG_MS }),
  "nothing about the mail": () => undefined,
  "a newer list each time": beat((_service, turn) => ({ list_seq: BigInt(10 + turn) })),
  "no list": beat(() => ({ list_seq: null })),
  "a list that nobody has read": beat(() => ({ list_read: false })),
  "another log": beat(() => ({ log_id: "l2" })),
  gaps: beat(() => ({ gaps: true })),
  "a copy given again": beat(() => ({ given_again: true })),
  "a topic that was taken off": beat(() => ({ taken_off: new Map([["no_right", ["T"]]]) })),
};

/** @internal What the host says to each message. */
export const WORDS: Readonly<
  Record<string, "handled" | "not-now" | "never" | "fails" | "silence">
> = { right: "handled", "not now": "not-now", never: "never", fails: "fails", silence: "silence" };

type RigEvent = Parameters<Rig["event"]>[0];

/** @internal What the host and the connection do in a play, and when. The service answers right for `rightFor`, and the first
 * heartbeat after that says that it has taken the topic `removes` off the list. */
export interface Start {
  readonly rightFor: number;
  readonly events: readonly (readonly [at: number, event: RigEvent])[];
  readonly removes?: string;
}

const RIGHT_MS = 100_000;
const LATER_MS = 120_000;
const ALL_MS = 10 * 60_000;

const changes = (topic: string, kind: "follow" | "unfollow" = "follow"): RigEvent => ({
  kind: "changes",
  changes: [{ id: `${kind} ${topic}`, topic, kind }],
});

const eachMinute = (eventOf: (minute: number) => RigEvent): Start["events"] =>
  [1, 2, 3, 4, 5, 6, 7, 8, 9].map((minute) => [minute * 60_000 - 5_000, eventOf(minute)]);

const goesOn = (kind: "close" | "end", at: number): Start["events"] => [
  [at, { kind, withinMs: ALL_MS - at }],
  [at, { kind: "roles-ended" }],
];

export const STARTS: Readonly<Record<string, Start>> = {
  right: { rightFor: 0, events: [] },
  "a follow": { rightFor: 0, events: [[0, changes("T")]] },
  "a removal by heartbeat": { rightFor: RIGHT_MS, events: [[0, changes("T")]], removes: "T" },
  "a time without a fault": { rightFor: RIGHT_MS, events: [] },
  "a new connection": {
    rightFor: 0,
    events: [
      [60_000, { kind: "down" }],
      [60_000, { kind: "up" }],
    ],
  },
  "a follow after ten seconds": { rightFor: 0, events: [[10_000, changes("T")]] },
  "a follow after a time without a fault": {
    rightFor: RIGHT_MS,
    events: [[LATER_MS, changes("T")]],
  },
  "an unfollow after a time without a fault": {
    rightFor: RIGHT_MS,
    events: [
      [0, changes("T")],
      [LATER_MS, changes("T", "unfollow")],
    ],
  },
  "a follow each minute": { rightFor: 0, events: eachMinute((minute) => changes(`T${minute}`)) },
  "new rights each minute": { rightFor: 0, events: eachMinute(() => ({ kind: "rights" })) },
  "a stop after ten seconds": { rightFor: 0, events: goesOn("close", 10_000) },
  "a stop after a time without a fault": { rightFor: RIGHT_MS, events: goesOn("close", LATER_MS) },
  "an end after a time without a fault": { rightFor: RIGHT_MS, events: goesOn("end", LATER_MS) },
};
