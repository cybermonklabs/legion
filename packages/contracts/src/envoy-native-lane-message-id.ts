import { ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX } from "./envoy-native-subjects";
import { isRandomId } from "./envoy-native-text";

/**
 * ENVOY_NOTIFICATIONS stores a JetStream answer aimed at a lane subject with no grant able to
 * refuse it, so a reader of a lane takes an id only in a form bound to that lane. The writer's own
 * record holds the nonce before its first publish, so every repeat carries the first's id. The Go
 * twin is packages/envoy/listenerwire/native's `lane_message_id.go`, and
 * `fixtures/envoy-native/lane-message-id.json` holds both to the same answers.
 */

export const LANE_MESSAGE_ID_FORMS = ["brokerwake", "notice.kept", "notice.catchup"] as const;
export type LaneMessageIdForm = (typeof LANE_MESSAGE_ID_FORMS)[number];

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

export function brokerWakeMessageId(nonce: string): string {
  return laneMessageId("brokerwake", nonce);
}

export function noticeKeptMessageId(nonce: string): string {
  return laneMessageId("notice.kept", nonce);
}

export function noticeCatchupMessageId(nonce: string): string {
  return laneMessageId("notice.catchup", nonce);
}

export function parseLaneMessageId(msgId: string): LaneMessageId | undefined {
  for (const form of LANE_MESSAGE_ID_FORMS) {
    if (msgId.startsWith(`${form}.`)) {
      const nonce = msgId.slice(form.length + 1);
      return isRandomId(nonce) ? { form, nonce } : undefined;
    }
  }
  return undefined;
}

export function laneMessageIdAllowed(laneSubject: string, msgId: string): boolean {
  const id = parseLaneMessageId(msgId);
  if (id === undefined) return false;
  const lane = FORM_LANES[id.form];
  return laneSubject.length > lane.length && laneSubject.startsWith(lane);
}
