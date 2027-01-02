import type { RecordView } from "./records";
import {
  missingSince,
  type NativeSessionPayload,
  PATH_LOSS,
  type ReplacedSession,
  type SessionPath,
} from "./records-native";
import { leftBehindWords } from "./session-mail-words";

const hasOpenMail = ({ path, connectedAt, owesNoLoss, answer }: ReplacedSession): boolean =>
  owesNoLoss !== true &&
  (path === "native" || connectedAt !== undefined) &&
  (answer === undefined || answer.answer === "later" || answer.answer === "unknown");

export function newPathAnswer(
  { binding: { sessionId }, native }: RecordView,
  path: SessionPath,
  pathPlace: number | null
): NativeSessionPayload | undefined {
  const last = native.pathAnswer;
  const place = pathPlace ?? (path === "native" ? last?.place : undefined);
  if (place === undefined || (last?.path === path && last.place === place)) return undefined;
  const pathAnswer = { path, place };
  const stoodOnNative = native.connectedAt !== undefined || native.list !== undefined;
  const stoodOn = last?.path ?? (stoodOnNative ? "native" : undefined);
  const isPutBack = path === "relay" && place === 0;
  const isLost = isPutBack || (last !== undefined && place < last.place);
  const lost = [
    ...(stoodOn !== undefined && stoodOn !== path && isLost
      ? [
          leftBehindWords(
            sessionId,
            sessionId,
            stoodOn === "native" ? missingSince(native) : undefined
          ),
        ]
      : []),
    ...(isPutBack && stoodOn !== "relay" ? native.replaced.filter(hasOpenMail) : []).map(
      (earlier) => leftBehindWords(earlier.session, sessionId, missingSince(earlier))
    ),
  ];
  if (lost.length === 0) return { pathAnswer };
  const id = PATH_LOSS + crypto.randomUUID();
  return { pathAnswer, notices: [{ id, text: lost.join(" ") }] };
}
