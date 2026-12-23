import { ApiError } from "../../api/client";
import { defineWriteKind } from "../writes/write-store";

export const interruptWrite = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  mayHaveLanded: (refusal) =>
    refusal instanceof ApiError &&
    refusal.status === 409 &&
    refusal.code === "AGENT_NO_ANSWER" &&
    refusal.stopNoAnswerCause !== "no_responder",
  name: "interrupt",
});
