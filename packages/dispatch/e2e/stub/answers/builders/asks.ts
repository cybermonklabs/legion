/** Builders for asks: one ask with its thread, an issue's asks, the reader's answers, Agree marks
 *  and ask counts, and ask writes. */
import { defineBuilder, defineTextBuilder } from "../answer";
import { textWithTree } from "../trees";

/** `GET /api/v1/asks/{id}`: by default an open question with an empty thread. */
export const askThread = defineTextBuilder(
  {
    name: "askThread",
    route: "/api/v1/asks/{id}",
    method: "GET",
    status: 200,
  },
  {
    ask: {
      id: "00000000-0000-4000-8000-000000000301",
      issue_key: "CORE-1",
      artifact_id: null,
      block_id: null,
      author: { kind: "session", id: "e2e-seed" },
      kind: "question",
      ...textWithTree("question", "readback-ask-question"),
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      opened_event_id: 1,
      created_at: "2026-01-01T00:00:00Z",
      referenced_by_count: 0,
      revision: 1,
      edited_at: null,
      asked_of: null,
      asked_of_by: null,
      asked_of_at: null,
      waiting_on: "human",
      waiting_on_person: "alice",
      options: [],
      answer: null,
    },
    replies: [],
    edits: [],
    answers: [],
    followers: [],
    claimant: null,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  }
);

/** `GET /api/v1/issues/{key}/asks`: an issue's asks, none by default. */
export const issueAsks = defineTextBuilder(
  {
    name: "issueAsks",
    route: "/api/v1/issues/{key}/asks",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/me/answers`: what the reader answered, newest first; none by default. */
export const myAnswers = defineTextBuilder(
  {
    name: "myAnswers",
    route: "/api/v1/me/answers",
    method: "GET",
    status: 200,
  },
  {
    rows: [],
    total: 0,
    limit: 50,
    offset: 0,
  }
);

/** `GET /api/v1/me/agreements`: the reader's own Agree marks on the asks its `ask` names, newest
 *  mark first; none by default, in one page of the route's largest, which Done reads. */
export const myAgreements = defineBuilder(
  {
    name: "myAgreements",
    route: "/api/v1/me/agreements",
    method: "GET",
    status: 200,
  },
  { rows: [], total: 0, limit: 200, offset: 0 }
);

/** `GET /api/v1/me/asks/waiting-count`: how many open asks wait on the reader, the asks part of
 *  the sidebar's and the compact header's Inbox number; none by default. */
export const asksWaitingCount = defineBuilder(
  {
    name: "asksWaitingCount",
    route: "/api/v1/me/asks/waiting-count",
    method: "GET",
    status: 200,
  },
  { count: 0 }
);

/** `GET /api/v1/me/asks/waiting-count` with a query key the route does not declare: the decoder
 *  refuses it before any read (`api/decode_v2.go`, `writeV2DecodeError`), naming the key, `shown`
 *  by default, and `session`, the one key the route declares. */
export const asksWaitingCountKeyRefused = defineBuilder(
  {
    name: "asksWaitingCountKeyRefused",
    route: "/api/v1/me/asks/waiting-count",
    method: "GET",
    status: 400,
  },
  {
    code: "QUERY_KEY_UNKNOWN",
    error: 'this route does not declare the query key "shown"; it declares session',
    key: "shown",
    declared: ["session"],
  }
);

/** `GET /api/v1/projects/{key}/asks/waiting-count`: the same count over one project's asks, which
 *  the project page's Blocked on you draws; none by default. */
export const projectAsksWaitingCount = defineBuilder(
  {
    name: "projectAsksWaitingCount",
    route: "/api/v1/projects/{key}/asks/waiting-count",
    method: "GET",
    status: 200,
  },
  { count: 0 }
);

/** `GET /api/v1/me/asks/by-session`: each session's counts of the asks it wrote that the Inbox
 *  lists, ordered by session id, which the Agents page and a machine page draw; none by default. */
export const sessionAskCounts = defineBuilder(
  {
    name: "sessionAskCounts",
    route: "/api/v1/me/asks/by-session",
    method: "GET",
    status: 200,
  },
  { sessions: [] }
);

export const snoozeAsk = defineBuilder(
  {
    name: "snoozeAsk",
    route: "/api/v1/me/asks/{id}/snooze",
    method: "PUT",
    status: 200,
  },
  {
    snoozed_until: "2099-01-01T00:00:00Z",
  }
);

/** `PUT /api/v1/me/asks/{id}/snooze` sent on a session cookie that `POST /auth/logout` signed out:
 *  the sign-in layer finds no person for it (`identity.Refusal`), and the handler answers that
 *  before it reads the ask (`api/server.go#actingPerson`). */
export const snoozeAskSignedOut = defineBuilder(
  {
    name: "snoozeAskSignedOut",
    route: "/api/v1/me/asks/{id}/snooze",
    method: "PUT",
    status: 401,
  },
  {
    code: "NO_IDENTITY",
    error: "unauthorized",
  }
);

/** `PUT /api/v1/me/asks/{id}/snooze` for an id the server holds no ask for, with a moment still
 *  ahead (`api/ask_snooze.go#snoozeAskIn`); its words name the id. */
export const snoozeAskMissing = defineBuilder(
  {
    name: "snoozeAskMissing",
    route: "/api/v1/me/asks/{id}/snooze",
    method: "PUT",
    status: 404,
  },
  {
    code: "NOT_FOUND",
    error: "no ask 00000000-0000-4000-8000-000000000301",
  }
);
