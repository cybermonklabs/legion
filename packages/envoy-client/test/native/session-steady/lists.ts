import {
  SESSION_LIST_STATUSES,
  type SessionListChange,
  type SessionListResult,
  type SessionListStatus,
} from "@legion/contracts/envoy-native";
import { list } from "../session-bench";
import { rightsAt } from "../session-judge/context";
import { type Answer, type Answers, LONG_MS, REFUSALS, SECOND_MS, type Service } from "./service";

type Change = Omit<SessionListChange, "request_id" | "presence">;
type ListAnswer = Answer<Change, SessionListResult>;

const OWN = rightsAt(0).context;
const OTHER = rightsAt(1).context;

const without = (all: readonly string[], some: readonly string[]) =>
  all.filter((topic) => !some.includes(topic));

const wanted = ({ add, remove, whole }: Change, { list: { topics } }: Service) =>
  whole ? add : [...without(topics, [...add, ...remove]), ...add];

const stored: ListAnswer = (change, service) => ({
  result: {
    status: "stored",
    list: service.grows({ topics: wanted(change, service) }),
    added: [],
    refused: [],
  },
});

const changed: ListAnswer = (_change, service) => ({
  result: { status: "changed", context_id: OWN, list: service.grows() },
});

const noList: ListAnswer = () => ({ result: { status: "no_list", last_write: null } });

const STATUSES: Readonly<Record<SessionListStatus, ListAnswer>> = {
  stored,
  changed,
  no_list: noList,
  ended: () => ({ result: { status: "ended" } }),
};

const right: ListAnswer = (change, service, turn) => {
  const { base } = change;
  const { log_id, list_seq } = service.list;
  return base === null || (base.log_id === log_id && base.list_seq === list_seq)
    ? stored(change, service, turn)
    : { result: { status: "changed", context_id: OWN, list: service.list } };
};

const always = (change: Partial<typeof list>, context_id = OWN): ListAnswer => {
  return () => ({ result: { status: "changed", context_id, list: { ...list, ...change } } });
};

const REMOVED: Readonly<Record<string, (turn: number) => string>> = {
  "T each time": () => "T",
  "T and U in turn": (turn) => (turn % 2 === 1 ? "T" : "U"),
  "U and T in turn": (turn) => (turn % 2 === 1 ? "U" : "T"),
  "a new topic each time": (turn) => `T${turn}`,
};

/** @internal The answer names a topic that the service has taken off the list. */
export const isRemoval = (name: string): boolean => name.includes(", taken off ");

const REMOVALS: Answers<Change, SessionListResult> = Object.fromEntries(
  (["stored", "changed"] as const).flatMap((status) =>
    Object.entries(REMOVED).map(([what, topicAt]): [string, ListAnswer] => [
      `${status}, taken off ${what}`,
      (change, service, turn) => {
        const topic = topicAt(turn);
        const topics = without(wanted(change, service), [topic]);
        const next = service.grows({ topics, taken_off: new Map([["no_right", [topic]]]) });
        service.list = { ...next, taken_off: new Map() };
        return {
          result:
            status === "stored"
              ? { status, list: next, added: [], refused: [] }
              : { status, context_id: OWN, list: next },
        };
      },
    ])
  )
);

/** @internal What the service can answer to a change of the list, the right answer first. */
export const LISTS: Answers<Change, SessionListResult> = {
  right,
  ...Object.fromEntries(SESSION_LIST_STATUSES.map((status) => [status, STATUSES[status]])),
  ...REMOVALS,
  ...REFUSALS,
  "changed, the same list each time": always({}),
  "changed, a list with the number 1 of another log": always({ log_id: "l2" }),
  "changed, a list of a new log each time": (change, service, turn) =>
    always({ log_id: `log-${turn}` })(change, service, turn),
  "changed, a list of two logs in turn": (change, service, turn) =>
    always({ log_id: turn % 2 === 1 ? "l1" : "l2" })(change, service, turn),
  "changed, the same list under other rights": always({}, OTHER),
  "changed, a newer list under other rights each time": (_change, service) => ({
    result: { status: "changed", context_id: OTHER, list: service.grows() },
  }),
  "stored, the same list each time": () => ({
    result: { status: "stored", list, added: [], refused: [] },
  }),
  "stored, without the topics": (_change, service) => ({
    result: { status: "stored", list: service.grows({ topics: [] }), added: [], refused: [] },
  }),
  "stored, a list of a new log each time": (change, service, turn) => ({
    result: {
      status: "stored",
      list: service.grows({ log_id: `log-${turn}`, topics: wanted(change, service) }),
      added: [],
      refused: [],
    },
  }),
  "stored, and each topic has to wait": ({ add }, service) => ({
    result: {
      status: "stored",
      list: service.grows(),
      added: [],
      refused: [],
      later: { topics: add, retry_after_ms: LONG_MS },
    },
  }),
  "stored, and each topic is refused": ({ add }, service) => ({
    result: {
      status: "stored",
      list: service.grows(),
      added: [],
      refused: add.map((topic) => ({ topic, reason: "no_right" })),
    },
  }),
  "no_list to a sign-in without the whole list": (change, service, turn) =>
    (change.whole ? stored : noList)(change, service, turn),
  "no_list to all but a sign-in, which is stored": (change, service, turn) =>
    (change.start ? stored : noList)(change, service, turn),
  "no_list to all but a sign-in, which hears changed": (change, service, turn) =>
    (change.start ? changed : noList)(change, service, turn),
  "no_list to all but the whole list, which has to wait for a second": (change, service, turn) =>
    change.whole
      ? { refusal: { code: "unavailable", retry_after_ms: SECOND_MS } }
      : noList(change, service, turn),
};
