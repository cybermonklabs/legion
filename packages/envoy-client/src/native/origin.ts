import {
  type AgentInputRefusal,
  type NativeOrigin,
  readNativeOrigin,
} from "@legion/contracts/envoy-native";
import type { AcceptedCopy } from "./frame-acceptance";

/** A copy's verified origin for the host, or the permanent refusal of an agent-input family copy
 *  the host must not handle, which the session dead-letters before its position passes the copy. */
export type CopyOrigin =
  | { readonly origin: NativeOrigin }
  | { readonly refused: AgentInputRefusal };

/**
 * The origin of a copy that passed the frame-acceptance rule: its `Envoy-Origin-Subject` and
 * `Envoy-Origin-Project` read by the contracts' `readNativeOrigin` for the receiving session and
 * the mailbox the frame names. Only an accepted frame's headers make a message an agent input; its
 * body and its stated sender never do, so the function takes no envelope.
 */
export function copyOrigin(accepted: AcceptedCopy): CopyOrigin {
  const { session, frame } = accepted;
  return readNativeOrigin({
    session,
    mailboxSubject: frame.subject,
    originSubject: frame.item.copy.origin_subject,
    originProject: frame.item.copy.origin_project,
  });
}
