import { sessionServiceReplyPrefix, tokenAnswerContextId } from "@legion/contracts/envoy-native";
import { MailLink } from "../../src/native/mail-link";
import type { SessionEvent, SessionRequest } from "../../src/native/session";
import { rightsTo, SESSION } from "./hub-bench";
import { MemoryHub } from "./memory-nats";
import { HUB_PRESENCE } from "./role-link-cases";
import { Timeline } from "./role-mail-runs/timeline";

export const SESSION_CALLS = {
  list: {
    verb: "list",
    request: {
      start: true,
      base: null,
      add: [],
      remove: [],
      whole: false,
      saved: [],
      new_session: false,
    },
  },
  mail: { verb: "mail", request: { after: new Map() } },
  receipt: {
    verb: "receipt",
    request: {
      mailbox_id: "m1",
      log_id: "l1",
      places: new Map(),
      handled: null,
      gaps: [],
      given_again: [],
    },
  },
  refuse: {
    verb: "refuse",
    request: { mailbox_id: "m1", session: SESSION, seq: 1n, reason: { kind: "unreadable" } },
  },
  read: {
    verb: "read",
    request: {
      log_id: "l1",
      log_seq: 1n,
      copy: { mailbox_id: "m1", session: SESSION, seq: 1n },
    },
  },
} as const satisfies Record<string, SessionRequest>;

export function linked(pathChange?: () => bigint | undefined) {
  const clock = new Timeline(0, 12);
  const hub = new MemoryHub(clock);
  const connection = hub.connect();
  const rights = rightsTo("ACME");
  const context = tokenAnswerContextId(rights, SESSION);
  const live: SessionEvent[] = [];
  const written: (readonly string[])[] = [];
  const link = new MailLink({
    connection,
    rights,
    session: SESSION,
    process: "p1",
    pathChange,
    presence: () => ({ presence: HUB_PRESENCE }),
    written: (value) => written.push(value),
    up: () => {},
    down: () => {},
    push: () => {},
    warn: () => {},
    live: (event) => live.push(event),
  });
  const reply = (index: number, body: string) => {
    const request_id = JSON.parse(new TextDecoder().decode(hub.published[index]?.data)).request_id;
    connection.publish(`${sessionServiceReplyPrefix(SESSION, context)}.${request_id}`, body);
  };
  return { clock, hub, connection, rights, context, live, written, link, reply };
}
