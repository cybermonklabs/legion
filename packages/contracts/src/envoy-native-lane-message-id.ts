import { ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX } from "./envoy-native-subjects";
import { isRandomId } from "./envoy-native-text";

/**
 * The `Nats-Msg-Id` of a message on a per-session lane: its writer's form, a dot, and the nonce the
 * writer's own record holds before its first publish, 128 bits as exactly 32 lowercase
 * hexadecimal digits with nothing after it, so every repeat of the publish carries the first's id.
 * The secrets broker writes `brokerwake` on its wake lane (ENVOY_BROKER_WAKE_PREFIX); the listener
 * writes `notice.kept` and catch-up `notice.catchup` on the notice lane (ENVOY_NOTICE_PREFIX).
 * ENVOY_NOTIFICATIONS stores a JetStream answer aimed at a lane subject with no grant able to
 * refuse it, so a reader of a lane takes an id only in a form bound to that lane, and any other id
 * there is forged. The Go twin is packages/envoy/listenerwire/native's `lane_message_id.go`, and
 * `fixtures/envoy-native/lane-message-id.json` holds both to the same answers.
 */

export const LANE_MESSAGE_ID_FORMS = ["brokerwake", "notice.kept", "notice.catchup"] as const;
export type LaneMessageIdForm = (typeof LANE_MESSAGE_ID_FORMS)[number];

/** The prefix of the lane each form is bound to. */
const FORM_LANES: Readonly<Record<LaneMessageIdForm, string>> = {
  brokerwake: ENVOY_BROKER_WAKE_PREFIX,
  "notice.kept": ENVOY_NOTICE_PREFIX,
  "notice.catchup": ENVOY_NOTICE_PREFIX,
};

export interface LaneMessageId {
  readonly form: LaneMessageIdForm;
  readonly nonce: string;
}

function laneMessageId(form: LaneMessageIdForm, nonce: string): string {
  if (!isRandomId(nonce)) {
    throw new Error(
      `not a lane message id's nonce, 32 lowercase hexadecimal digits: ${JSON.stringify(nonce)}`
    );
  }
  return `${form}.${nonce}`;
}

/** The secrets broker's wake id, `brokerwake.<nonce>`. */
export function brokerWakeMessageId(nonce: string): string {
  return laneMessageId("brokerwake", nonce);
}

/** The listener's notice id, `notice.kept.<nonce>`. */
export function noticeKeptMessageId(nonce: string): string {
  return laneMessageId("notice.kept", nonce);
}

/** Catch-up's notice id, `notice.catchup.<nonce>`. */
export function noticeCatchupMessageId(nonce: string): string {
  return laneMessageId("notice.catchup", nonce);
}

/** The form and nonce of `msgId`, or undefined for any id no lane's writer writes. */
export function parseLaneMessageId(msgId: string): LaneMessageId | undefined {
  for (const form of LANE_MESSAGE_ID_FORMS) {
    if (msgId.startsWith(`${form}.`)) {
      const nonce = msgId.slice(form.length + 1);
      return isRandomId(nonce) ? { form, nonce } : undefined;
    }
  }
  return undefined;
}

/** Whether a message stored under `laneSubject` may carry `msgId` as its `Nats-Msg-Id`: an id
 *  that parses, in a form bound to the lane `laneSubject` is under. */
export function laneMessageIdAllowed(laneSubject: string, msgId: string): boolean {
  const id = parseLaneMessageId(msgId);
  if (id === undefined) return false;
  const lane = FORM_LANES[id.form];
  return laneSubject.length > lane.length && laneSubject.startsWith(lane);
}
