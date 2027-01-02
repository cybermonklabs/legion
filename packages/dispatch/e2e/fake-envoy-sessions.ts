import { type ExpectsReply, NO_LIVE_SESSION, type TmuxPlace } from "@legion/contracts";

/** The listener's live window: a presence record past it says that the session does not answer. */
const LIVE_WINDOW_MS = 5 * 60_000;

export interface HeldSession {
  readonly session_id: string;
  readonly title: string;
  readonly dir?: string;
  readonly machine_id?: string;
  readonly host?: string;
  readonly tmux_place?: TmuxPlace;
  readonly roles?: readonly string[];
  readonly capabilities?: readonly string[];
  readonly last_seen?: number;
}

export interface SessionRow {
  readonly session: HeldSession;
  readonly state: "live" | "unresponsive" | "stopped" | "unknown";
  /** Whether a presence record says that the session runs. */
  readonly present: boolean;
  /** Whether a question about this session alone gets no answer. */
  readonly unreadable: boolean;
  readonly handoff: boolean;
}

export type SendOutcome = "connected" | "stopped" | "handed_off" | "unknown" | "unavailable";

export interface SentMessage {
  readonly target_session: string;
  readonly source: string;
  readonly message: string;
  readonly payload: string;
  readonly idempotency_key: string;
  readonly urgency: string;
  readonly expects_reply: ExpectsReply;
  readonly connected_only?: boolean;
}

export interface SessionFacts {
  readonly rows: () => readonly SessionRow[];
  /** How long to wait before the lists can be asked again, 0 where nobody answers, and undefined where they answer. */
  readonly listsAway: () => number | undefined;
  /** Envoy read the session's record and heard it, so its lists name the session again. */
  readonly heard: (sessionID: string) => void;
  readonly follows: (subject: string) => readonly object[];
  readonly unfollow: (sessionID: string, topics: readonly string[]) => void;
  readonly send: (message: SentMessage) => Promise<SendOutcome>;
  readonly store: (publicationID: string) => boolean;
}

interface ResolveQuestion {
  readonly session_id: string;
  readonly connected_only: boolean;
  readonly envelope: {
    readonly source: string;
    readonly payload_summary: string;
    readonly payload: string;
    readonly dedupe_key: string;
    readonly urgency: string;
    readonly expects_reply: ExpectsReply;
  };
}

interface EventFrame {
  readonly payload?: { readonly body?: unknown };
}

function away(retryAfterSeconds = 0): Response {
  return Response.json(
    {
      error:
        retryAfterSeconds > 0
          ? "the list is refilling; try again in a moment"
          : "nats: no responders available",
      reason: retryAfterSeconds > 0 ? "refilling" : "failed",
      retry_after_ms: retryAfterSeconds * 1000,
    },
    { status: 503 }
  );
}

function lastSeen({ session, state }: SessionRow, now: number): number {
  const seen = session.last_seen ?? now;
  return state === "unresponsive" ? Math.min(seen, now - LIVE_WINDOW_MS - 60_000) : seen;
}

function presence(row: SessionRow, now: number): object {
  const { session } = row;
  return {
    record: {
      capabilities: session.capabilities ?? [],
      client_instance_id: `the-process-of-${session.session_id}`,
      dir: session.dir ?? "",
      host: session.host ?? session.machine_id ?? "",
      machine_id: session.machine_id ?? "",
      session_id: session.session_id,
      title: session.title,
      ...(session.tmux_place === undefined ? {} : { tmux_place: session.tmux_place }),
    },
    session_id: session.session_id,
    stored_at: lastSeen(row, now),
  };
}

function resolved(sessionID: string, row: SessionRow | undefined, now: number): object {
  return {
    outcome: "session",
    session: {
      capabilities: row?.session.capabilities ?? [],
      from_record: row !== undefined && !row.present,
      handoff: row?.handoff ?? false,
      last_seen: row === undefined ? 0 : lastSeen(row, now),
      session_id: sessionID,
      state: row?.state ?? "unknown",
      title: row?.session.title ?? "",
    },
  };
}

/** The envelope holds the first line of a message, and the frame beside it holds all of a longer one. */
function messageOf({ payload, payload_summary }: ResolveQuestion["envelope"]): string {
  const frame = JSON.parse(payload || "{}") as EventFrame & { readonly event?: EventFrame };
  const body = (frame.event ?? frame).payload?.body;
  const start = payload_summary.replace(/…$/, "");
  return typeof body === "string" && body.trimStart().startsWith(start) ? body : payload_summary;
}

async function resolve(question: ResolveQuestion, facts: SessionFacts): Promise<Response> {
  const { envelope, session_id } = question;
  const outcome = await facts.send({
    connected_only: question.connected_only,
    expects_reply: envelope.expects_reply,
    idempotency_key: envelope.dedupe_key.slice(`agent.${session_id}.`.length),
    message: messageOf(envelope),
    payload: envelope.payload,
    source: envelope.source,
    target_session: session_id,
    urgency: envelope.urgency,
  });
  if (outcome === "unavailable") return away();
  return Response.json({
    outcome,
    ...(outcome === "unknown" ? { error: `${NO_LIVE_SESSION} ${session_id}` } : {}),
  });
}

/**
 * Answers one question of a Dispatch that runs with DISPATCH_TEST_SESSIONS_AT_ENVOY_URL
 * (packages/envoy/cmd/dispatch/sessions_testhooks.go), in the words of Envoy's endpoints for Dispatch.
 */
export async function answerDispatch(
  question: string,
  body: unknown,
  facts: SessionFacts
): Promise<Response> {
  const now = Date.now();
  const listsAway = facts.listsAway();
  switch (question) {
    case "every-session":
      if (listsAway !== undefined) return away(listsAway);
      return Response.json(
        facts
          .rows()
          .filter((row) => row.present)
          .map((row) => presence(row, now))
      );
    case "present": {
      const { session_ids } = body as { readonly session_ids: readonly string[] };
      return Response.json(
        facts
          .rows()
          .filter((row) => row.present && !row.unreadable)
          .filter((row) => session_ids.includes(row.session.session_id))
          .map((row) => presence(row, now))
      );
    }
    case "roles":
      if (listsAway !== undefined) return away(listsAway);
      return Response.json({
        outcome: "roles",
        registered: facts
          .rows()
          .filter((row) => row.present)
          .map(({ session }) => ({ roles: session.roles ?? [], session_id: session.session_id })),
        unregistered: [],
      });
    case "read": {
      const { session_id } = body as { readonly session_id: string };
      const row = facts.rows().find(({ session }) => session.session_id === session_id);
      if (row?.unreadable) return away();
      if (row?.state === "live") facts.heard(session_id);
      return Response.json(resolved(session_id, row, now));
    }
    case "resolve":
      return resolve(body as ResolveQuestion, facts);
    case "store":
      return Response.json(
        facts.store((body as { readonly publication_id: string }).publication_id)
      );
    case "follows":
      if (listsAway !== undefined) return away(listsAway);
      return Response.json(facts.follows((body as { readonly subject: string }).subject));
    case "unfollow": {
      const { session_id, topics } = body as {
        readonly session_id: string;
        readonly topics: readonly string[];
      };
      facts.unfollow(session_id, topics);
      return Response.json(topics);
    }
    default:
      return Response.json({ error: `no question ${question}` }, { status: 404 });
  }
}
