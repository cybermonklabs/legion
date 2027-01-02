import { COMMIT_ID_PATTERN } from "./dispatch-tools-constants";
import { decodeEnvelope, type Envelope } from "./envelope.generated";
import { JSON_SEQUENCE_MAX } from "./envoy-native-frames";
import { RecordReader, requestId } from "./envoy-native-record-reader";
import {
  answerText,
  count,
  messageContentText,
  messageId,
  present,
  readAnswer,
  readMessageContent,
  type SessionCallAnswer,
  type SessionMessageContent,
  storeId,
  word,
} from "./envoy-native-session-call";
import { checked, number, objectText, quoted } from "./envoy-native-text";
import { GITHUB_CI_KIND, GITHUB_TOPIC_PREFIX } from "./subject";

export { UnreadableSessionAnswer } from "./envoy-native-session-call";

/**
 * A CI event in a mailbox, and the call by which a session gets its text. The mailbox holds only a reference:
 * an envelope of Envoy's own on the event's subject. `read` with `one`, on
 * `envoy.catchup.v1.read.session.<session>.<context>` (`sessionServiceSubject`), asks for the event itself by the
 * number of that message in the log. The Go twin is `session_read.go` of `packages/envoy/listenerwire/native`, and
 * both run `fixtures/envoy-native/session-read.json`. The call follows the rules of `envoy-native-session-mail.ts`:
 * a decoder passes over a field that it does not know, and an encoder refuses what its decoder refuses.
 */
export const SESSION_READ_VERB = "read";
/**
 * What became of a read of one message. `too_large` does not fit into an answer, and the text of `ended` can no
 * longer be had. `not_for_you` says that no CI event which this session may read has that number. A session counts
 * a later release's word as `ended`.
 */
export const SESSION_READ_ONE_STATUSES = ["message", "too_large", "ended", "not_for_you"] as const;
/** The subject of a CI event, which ends in the event's action. */
export const CI_REFERENCE_SUBJECT_PATTERN = new RegExp(
  `^${GITHUB_TOPIC_PREFIX.replaceAll(".", "\\.")}[^.]+\\.[^.]+\\.${GITHUB_CI_KIND}\\.[^.]+\\.([^.]+)$`
);
/** A repository's name with its owner. */
export const CI_REFERENCE_REPOSITORY_PATTERN = /^[^/]+\/[^/]+$/;

/**
 * What the reference of a CI event says of it. `repository` has its owner, and is the repository's name when the
 * event came, also on a subject that has a former one. `kind` is GitHub's name of the event, also one of a later release.
 * `action` is GitHub's action, or the state of a `status`. `context` is the name of a check, which only a `status`
 * has. `object_id` is GitHub's id of the check run, suite, job or run, and the number of a `pull_request`.
 */
export interface CiReference {
  readonly repository: string;
  readonly head_sha: string;
  readonly kind: string;
  readonly action: string;
  readonly context?: string;
  readonly object_id?: number;
  readonly attempt?: number;
}

/** The place of a copy in a mailbox. */
export interface SessionCopyPlace {
  readonly mailbox_id: string;
  readonly session: string;
  readonly seq: bigint;
}

/**
 * Asks for the message `log_seq` of the log `log_id`. `copy` is the copy that names it: with it a
 * session gets the event also after it has ended its follow, and without it only what it follows now.
 */
export interface SessionReadOneRequest {
  readonly request_id: string;
  readonly log_id: string;
  readonly log_seq: bigint;
  readonly copy?: SessionCopyPlace;
}

/** A message of the log, outside any mailbox. */
export interface SessionStoredMessage extends SessionMessageContent {
  readonly log_seq: bigint;
  readonly kind: "message";
  readonly message_id: string;
}

/**
 * `status` is a word of `SESSION_READ_ONE_STATUSES` or of a later release. `message` stands beside the status
 * `message` alone.
 */
export interface SessionReadOneResult {
  readonly status: string;
  readonly message?: SessionStoredMessage;
}

/**
 * Reads the message `body` on `subject` as the reference of a CI event. It gives `undefined` for a message that is
 * none, as the event itself or a body that is no envelope, and throws for a reference that cannot be read. It does
 * not check where the reference says that the event lies, since only the service reads that.
 */
export function decodeCiReference(subject: string, body: string): CiReference | undefined {
  const action = CI_REFERENCE_SUBJECT_PATTERN.exec(subject)?.[1];
  if (action === undefined) return undefined;
  let envelope: Envelope;
  try {
    envelope = decodeEnvelope(body);
  } catch {
    return undefined;
  }
  if (envelope.source !== "envoy") return undefined;
  const what = "CI reference";
  const outer = RecordReader.of(what, envelope);
  if (envelope.topic !== subject) outer.fail("topic is not its subject");
  const reader = RecordReader.parse(what, outer.string("payload"));
  return {
    repository: reader
      .object("repository")
      .matching(
        "full_name",
        (name) => CI_REFERENCE_REPOSITORY_PATTERN.test(name),
        "an owner and a name"
      ),
    head_sha: reader.matching(
      "head_sha",
      (commit) => COMMIT_ID_PATTERN.test(commit),
      "a whole commit id"
    ),
    kind: word(reader, "kind"),
    action,
    ...(reader.has("context")
      ? { context: reader.matching("context", (name) => name !== "", "the name of a check") }
      : {}),
    ...(reader.has("object_id")
      ? { object_id: reader.integer("object_id", JSON_SEQUENCE_MAX, 1) }
      : {}),
    ...(reader.has("attempt") ? { attempt: reader.integer("attempt", JSON_SEQUENCE_MAX, 1) } : {}),
  };
}

export function decodeSessionReadOneRequest(body: string | Uint8Array): SessionReadOneRequest {
  const reader = RecordReader.parse("session read request", body);
  const request_id = requestId(reader);
  const one = reader.object("one");
  return {
    request_id,
    log_id: storeId(one, "log_id"),
    log_seq: count(one, "log_seq"),
    ...(one.has("mailbox_id") || one.has("session") || one.has("seq")
      ? {
          copy: {
            mailbox_id: storeId(one, "mailbox_id"),
            session: one.session("session"),
            seq: count(one, "seq"),
          },
        }
      : {}),
  };
}

export function encodeSessionReadOneRequest(request: SessionReadOneRequest): string {
  const { copy } = request;
  const text = objectText([
    ["request_id", quoted(request.request_id)],
    [
      "one",
      objectText([
        ["log_id", quoted(request.log_id)],
        ["log_seq", number(request.log_seq)],
        ...(copy === undefined
          ? []
          : ([
              ["mailbox_id", quoted(copy.mailbox_id)],
              ["session", quoted(copy.session)],
              ["seq", number(copy.seq)],
            ] as const)),
      ]),
    ],
  ]);
  return checked(text, decodeSessionReadOneRequest);
}

/** Throws an `UnreadableSessionAnswer` where only the request's id can be read. A session counts that answer as `ended`. */
export function decodeSessionReadOneAnswer(
  body: string | Uint8Array
): SessionCallAnswer<SessionReadOneResult> {
  return readAnswer("session read answer", body, (result) => {
    const status = word(result, "status");
    if (status !== "message") return { status };
    const message = result.object("message");
    return {
      status,
      message: {
        log_seq: count(message, "log_seq"),
        kind: message.oneOf("kind", ["message"]),
        message_id: messageId(message),
        ...readMessageContent(message),
      },
    };
  });
}

export function encodeSessionReadOneAnswer(
  answer: SessionCallAnswer<SessionReadOneResult>
): string {
  const text = answerText(answer, ({ status, message }) => {
    if (!(SESSION_READ_ONE_STATUSES as readonly string[]).includes(status)) {
      throw new Error(
        `a status ${quoted(status)} is none of ${SESSION_READ_ONE_STATUSES.join(", ")}`
      );
    }
    if (message !== undefined && status !== "message") {
      throw new Error(`message beside the status ${status}`);
    }
    return objectText([
      ["status", quoted(status)],
      ...present("message", message, (stored) =>
        objectText([
          ["log_seq", number(stored.log_seq)],
          ["kind", quoted(stored.kind)],
          ["message_id", quoted(stored.message_id)],
          ...messageContentText(stored),
        ])
      ),
    ]);
  });
  return checked(text, decodeSessionReadOneAnswer);
}
