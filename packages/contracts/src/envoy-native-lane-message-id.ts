import { metered } from "./cost-meter";
import { ENVOY_BROKER_WAKE_PREFIX, ENVOY_NOTICE_PREFIX } from "./envoy-native-subjects";
import { isRandomId } from "./envoy-native-text";

export const LANE_MESSAGE_ID_FORMS = [
  "brokerwake",
  "notice.kept",
  "notice.catchup",
  "notice.role",
] as const;
export type LaneMessageIdForm = (typeof LANE_MESSAGE_ID_FORMS)[number];

const FORM_LANES: Readonly<Record<LaneMessageIdForm, string>> = {
  brokerwake: ENVOY_BROKER_WAKE_PREFIX,
  "notice.kept": ENVOY_NOTICE_PREFIX,
  "notice.catchup": ENVOY_NOTICE_PREFIX,
  "notice.role": ENVOY_NOTICE_PREFIX,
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

export function noticeRoleMessageId(nonce: string): string {
  return laneMessageId("notice.role", nonce);
}

function parseLaneMessageIdUnmetered(msgId: string): LaneMessageId | undefined {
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

export const parseLaneMessageId = metered("parseLaneMessageId", parseLaneMessageIdUnmetered);
