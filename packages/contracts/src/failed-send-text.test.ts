import { expect, test } from "bun:test";

import {
  DELETED_POST_DELIVERY_ERROR,
  failedSendText,
  ROLE_SEND_UNREAD_CAUSE,
  sendNeverTried,
} from "./dispatch-api-constants";

const first_tried_at = "2026-12-27T10:02:40.500000Z";
const stopped_at = "2026-12-28T10:02:59Z";
const moment = (at: string) => `<${at}>`;

for (const { name, reason, attempt, words, never = false } of [
  ...(
    [
      ["2026-12-27T10:03:41Z", "1 minute"],
      ["2026-12-27T10:14:50Z", "12 minutes"],
      ["2026-12-27T12:02:10Z", "1 hour"],
      ["2026-12-28T10:02:39Z", "24 hours"],
      ["2026-12-30T10:02:44Z", "72 hours"],
    ] as const
  ).map(([stopped, span]) => ({
    name: `a send tried for ${span} says how long, in its largest whole unit`,
    reason: "no live session s1",
    attempt: { first_tried_at, stopped_at: stopped },
    words: `no live agent s1. First tried at <${first_tried_at}>. Dispatch gave up after ${span}, at <${stopped}>.`,
  })),
  {
    name: "a send that ended less than a minute after its first try says one time",
    reason: "no live session s1",
    attempt: { first_tried_at, stopped_at: "2026-12-27T10:03:40Z" },
    words: `no live agent s1. Dispatch tried at <${first_tried_at}> and gave up within a minute.`,
  },
  {
    name: "a send that was never tried says so",
    reason: "not sent",
    attempt: { stopped_at },
    words: `not sent. Dispatch never tried to send it, and gave up at <${stopped_at}>.`,
    never: true,
  },
  {
    name: "a stored cause that says session reads as the agent",
    reason: ROLE_SEND_UNREAD_CAUSE,
    attempt: { first_tried_at, stopped_at: "2026-12-27T10:03:40Z" },
    words: `Envoy stored the message for the role, and no agent confirmed in time that it read it; the message may already have been delivered. Dispatch tried at <${first_tried_at}> and gave up within a minute.`,
  },
  {
    name: "a role's stored cause reads as the agent and keeps its code",
    reason: "no running session holds this role (`session_stopped`)",
    attempt: {},
    words: "no running agent holds this role (`session_stopped`)",
  },
  {
    name: "a stored cause of a CI finding reads as the agent",
    reason: "the recorded session no longer holds the active CI fix for this finding",
    attempt: {},
    words: "the recorded agent no longer holds the active CI fix for this finding",
  },
  {
    name: "a stored cause that names what the session owns reads as the agent",
    reason: "could not read the receiving session's audience",
    attempt: {},
    words: "could not read the receiving agent's audience",
  },
  {
    name: "a cause that says which send failed names the agent by its id",
    reason: "envoy listener: the send to session file-sync: nats: timeout",
    attempt: {},
    words: "envoy listener: the send to agent file-sync: nats: timeout",
  },
  {
    name: "a cause that refuses an agent's id names the agent",
    reason: 'no message can go to session "a b": the id holds a space',
    attempt: {},
    words: 'no message can go to agent "a b": the id holds a space',
  },
  {
    name: "a refused mode names the agent and keeps the title that its owner chose",
    reason: "session s1 (fix the session store) does not advertise steer",
    attempt: {},
    words: "agent s1 (fix the session store) does not advertise steer",
  },
  {
    name: "a cause of another program keeps session where it describes another noun",
    reason: "API error 401: the session token has expired",
    attempt: {},
    words: "API error 401: the session token has expired",
  },
  {
    name: "a cause that names an agent by its id says agent, whatever word the id starts with",
    reason: "no live session file-sync",
    attempt: {},
    words: "no live agent file-sync",
  },
  {
    name: "a plugin's cause says agent in each of its sentences",
    reason:
      "This session could not save in time what the Stop did to this message. Its outcome is not known, and the session does not run it by itself.",
    attempt: {},
    words:
      "This agent could not save in time what the Stop did to this message. Its outcome is not known, and the agent does not run it by itself.",
  },
  {
    name: "a reason that ends its own sentence gets no second full stop",
    reason: "The listener did not answer.",
    attempt: { stopped_at },
    words: `The listener did not answer. Dispatch never tried to send it, and gave up at <${stopped_at}>.`,
    never: true,
  },
  {
    name: "an attempt with no stop reads as its reason alone",
    reason: "not sent",
    attempt: {},
    words: "not sent",
  },
  {
    name: "an attempt that the post's delete ended reads as its reason alone",
    reason: DELETED_POST_DELIVERY_ERROR,
    attempt: { first_tried_at, stopped_at },
    words: DELETED_POST_DELIVERY_ERROR,
  },
]) {
  test(name, () => {
    expect(failedSendText(reason, attempt, moment)).toBe(words);
    expect(sendNeverTried(attempt)).toBe(never);
  });
}
