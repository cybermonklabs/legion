import {
  decodeRoleCatchupAnswer,
  encodeRoleCatchupRequest,
  type RoleCatchupAnswer,
  type RoleCatchupRequest,
  roleCatchupSubject,
} from "@legion/contracts/envoy-native";
import type { NativePeriods } from "./clock";
import type { ContextInbox, InboxOutcome } from "./inbox";
import { wireText } from "./wire-text";

export function readRoleCatchup(
  inbox: ContextInbox,
  session: string,
  context: string,
  request: RoleCatchupRequest,
  periods: NativePeriods
): Promise<InboxOutcome<RoleCatchupAnswer>> {
  return inbox.request<RoleCatchupAnswer>(
    roleCatchupSubject(session, context),
    encodeRoleCatchupRequest(request),
    periods.catchupAnswerWaitMs,
    (message) => {
      try {
        return { value: decodeRoleCatchupAnswer(wireText(message.data), request) };
      } catch {
        return { drop: "undecodable_answer" };
      }
    }
  );
}
