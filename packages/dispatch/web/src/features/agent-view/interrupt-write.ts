import { ApiError } from "../../api/client";
import { defineWriteKind } from "../writes/write-store";

/**
 * A Stop of a session's turn (`interruptRequest`), which keeps no record. Dispatch refuses it with
 * `409 AGENT_NO_ANSWER` where the session gave the stop no answer: but for the cause
 * `no_responder`, where no session heard it, the session may still stop the turn, so that refusal
 * leaves open whether the stop was made (`WriteKind.mayHaveLanded`), and the press the stop began
 * under lives on through the frame that would draw the turn's end (`pressFollowsWrite`).
 */
export const interruptWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  mayHaveLanded: (refusal) =>
    refusal instanceof ApiError &&
    refusal.status === 409 &&
    refusal.code === "AGENT_NO_ANSWER" &&
    refusal.stopNoAnswerCause !== "no_responder",
  name: "interrupt",
});
