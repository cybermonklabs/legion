import { hostRecord, type RecordView } from "./records";
import {
  missingSince,
  type NativeSessionPayload,
  PATH_LOSS,
  type ReplacedSession,
  type SessionPath,
} from "./records-native";
import type { OpenRecord } from "./session-mail-host";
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

export function tellsPathLoss(host: {
  readonly record: () => Promise<OpenRecord | undefined>;
  readonly show: (text: string) => Promise<boolean>;
  readonly failed: (error: unknown) => void;
}): (path: SessionPath, place: number | null) => void {
  let told: string | undefined;
  let work: Promise<void> = Promise.resolve();
  const take = async (path: SessionPath, place: number | null): Promise<void> => {
    const own = await host.record();
    const read = await own?.records.read(own.binding);
    if (own === undefined || read?.kind !== "found") return;
    const answer = newPathAnswer(read.value, path, place);
    if (answer === undefined) return;
    const { pathAnswer, notices = [] } = answer;
    const loss = JSON.stringify([own.binding.sessionId, pathAnswer]);
    if (loss !== told) for (const { text } of notices) if (!(await host.show(text))) return;
    told = loss;
    const saved = hostRecord(own.binding, "native-session", { pathAnswer }, Date.now());
    const write = await own.records.append(own.binding, [saved]);
    if (write.kind === "unavailable") throw new Error(write.reason);
  };
  return (path, place) => {
    work = work.then(() => take(path, place)).catch(host.failed);
  };
}
